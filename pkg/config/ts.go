package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// loadCloudflareTS parses cloudflare.config.ts (and companion wrangler.config.ts
// if present in the same directory) using a pure-Go TypeScript expression evaluator
// with zero Node.js dependency.
func loadCloudflareTS(configPath string, opts LoadOptions) (*WorkerConfig, error) {
	cfSrc, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var wrSrc []byte
	wrPath := filepath.Join(filepath.Dir(configPath), "wrangler.config.ts")
	if b, readErr := os.ReadFile(wrPath); readErr == nil {
		wrSrc = b
	}
	return ParseCloudflareTS(cfSrc, wrSrc, opts)
}

// ParseCloudflareTS parses cloudflare.config.ts (and optional companion
// wrangler.config.ts bytes) in pure Go.
func ParseCloudflareTS(cfSrc, wranglerSrc []byte, opts LoadOptions) (*WorkerConfig, error) {
	cfVal, err := evalTSModule(string(cfSrc), opts)
	if err != nil {
		return nil, fmt.Errorf("parse cloudflare.config.ts: %w", err)
	}
	rootObj, ok := cfVal.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("cloudflare.config.ts default export must evaluate to an object, got %T", cfVal)
	}
	workerObj, ok := rootObj["worker"].(map[string]any)
	if !ok {
		return nil, errors.New("cloudflare.config.ts default export is missing \"worker\" object")
	}

	cfg, err := mapCFWorkerObject(workerObj)
	if err != nil {
		return nil, fmt.Errorf("cloudflare.config.ts: %w", err)
	}

	if len(wranglerSrc) > 0 {
		wrVal, err := evalTSModule(string(wranglerSrc), opts)
		if err != nil {
			return nil, fmt.Errorf("parse wrangler.config.ts: %w", err)
		}
		if wrObj, ok := wrVal.(map[string]any); ok {
			if dir, ok := wrObj["assetsDirectory"].(string); ok && dir != "" {
				if cfg.Assets == nil {
					cfg.Assets = &AssetsConfig{}
				}
				cfg.Assets.Directory = dir
			}
		}
	}

	return cfg, nil
}

func mapCFWorkerObject(w map[string]any) (*WorkerConfig, error) {
	cfg := &WorkerConfig{}
	if v, ok := getString(w, "name"); ok {
		cfg.Name = v
	}
	if v, ok := getString(w, "accountId", "account_id"); ok {
		cfg.AccountID = v
	}
	if v, ok := getString(w, "entrypoint", "main"); ok {
		cfg.Main = v
	}
	if v, ok := getString(w, "compatibilityDate", "compatibility_date"); ok {
		cfg.CompatibilityDate = v
	}
	if v, ok := getStringSlice(w, "compatibilityFlags", "compatibility_flags"); ok {
		cfg.CompatibilityFlags = v
	}
	if v, ok := getBool(w, "workersDev", "workers_dev"); ok {
		cfg.WorkersDev = boolPtr(v)
	}
	if v, ok := getBool(w, "previewUrls", "preview_urls"); ok {
		cfg.PreviewURLs = boolPtr(v)
	}
	if v, ok := getBool(w, "keepVars", "keep_vars"); ok {
		cfg.KeepVars = boolPtr(v)
	}
	if v, ok := getBool(w, "noBundle", "no_bundle"); ok {
		cfg.NoBundle = boolPtr(v)
	}
	if v, ok := getBool(w, "minify"); ok {
		cfg.Minify = boolPtr(v)
	}

	// Domains.
	if domains, ok := getStringSlice(w, "domains"); ok {
		cfg.Domains = append(cfg.Domains, domains...)
	}

	// Assets.
	if assetsObj, ok := w["assets"].(map[string]any); ok {
		ac := &AssetsConfig{}
		if v, ok := getString(assetsObj, "directory"); ok {
			ac.Directory = v
		}
		if v, ok := getString(assetsObj, "binding"); ok {
			ac.Binding = v
		}
		if v, ok := getString(assetsObj, "htmlHandling", "html_handling"); ok {
			ac.HTMLHandling = v
		}
		if v, ok := getString(assetsObj, "notFoundHandling", "not_found_handling"); ok {
			ac.NotFoundHandling = v
		}
		if v, ok := getString(assetsObj, "basePath", "base_path"); ok {
			ac.BasePath = v
		}
		if rwf, exists := assetsObj["runWorkerFirst"]; exists && rwf != nil && rwf != tsUndefined {
			parsed, err := parseAnyRunWorkerFirst(rwf)
			if err != nil {
				return nil, err
			}
			ac.RunWorkerFirst = parsed
		} else if rwf, exists := assetsObj["run_worker_first"]; exists && rwf != nil && rwf != tsUndefined {
			parsed, err := parseAnyRunWorkerFirst(rwf)
			if err != nil {
				return nil, err
			}
			ac.RunWorkerFirst = parsed
		}
		cfg.Assets = ac
	}

	// Triggers (array or object of trigger lists).
	if rawTriggers, exists := w["triggers"]; exists && rawTriggers != nil && rawTriggers != tsUndefined {
		var items []any
		switch t := rawTriggers.(type) {
		case []any:
			items = t
		case map[string]any:
			for _, v := range t {
				if arr, ok := v.([]any); ok {
					items = append(items, arr...)
				}
			}
		}
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			kind, _ := m["type"].(string)
			switch kind {
			case "cron", "schedule":
				if cron, ok := getString(m, "cron", "schedule", "expression"); ok && cron != "" {
					cfg.Crons = append(cfg.Crons, cron)
				}
			default:
				// triggers.fetch({ pattern, zone, zoneId, customDomain })
				if pattern, ok := getString(m, "pattern"); ok && pattern != "" {
					if custom, _ := getBool(m, "customDomain", "custom_domain"); custom {
						cfg.Domains = append(cfg.Domains, pattern)
					} else {
						zoneName, _ := getString(m, "zone", "zoneName", "zone_name")
						zoneID, _ := getString(m, "zoneId", "zone_id")
						cfg.Routes = append(cfg.Routes, RouteConfig{
							Pattern:  pattern,
							ZoneName: zoneName,
							ZoneID:   zoneID,
						})
					}
				}
			}
		}
	}

	// Observability.
	if obsObj, ok := w["observability"].(map[string]any); ok {
		obs := &ObservabilityConfig{}
		if v, ok := getBool(obsObj, "enabled"); ok {
			obs.Enabled = boolPtr(v)
		}
		if v, ok := getFloat(obsObj, "headSamplingRate", "head_sampling_rate"); ok {
			obs.HeadSamplingRate = &v
		}
		if logsObj, ok := obsObj["logs"].(map[string]any); ok {
			logs := &ObservabilityLogs{}
			if v, ok := getBool(logsObj, "enabled"); ok {
				logs.Enabled = boolPtr(v)
			}
			if v, ok := getFloat(logsObj, "headSamplingRate", "head_sampling_rate"); ok {
				logs.HeadSamplingRate = &v
			}
			if v, ok := getBool(logsObj, "invocationLogs", "invocation_logs"); ok {
				logs.InvocationLogs = boolPtr(v)
			}
			obs.Logs = logs
		}
		if tracesObj, ok := obsObj["traces"].(map[string]any); ok {
			traces := &ObservabilityTraces{}
			if v, ok := getBool(tracesObj, "enabled"); ok {
				traces.Enabled = boolPtr(v)
			}
			if v, ok := getFloat(tracesObj, "headSamplingRate", "head_sampling_rate"); ok {
				traces.HeadSamplingRate = &v
			}
			obs.Traces = traces
		}
		cfg.Observability = obs
	}

	// Placement.
	if plObj, ok := w["placement"].(map[string]any); ok {
		pl := &PlacementConfig{}
		if v, ok := getString(plObj, "mode"); ok {
			pl.Mode = v
		}
		if v, ok := getString(plObj, "hint"); ok {
			pl.Hint = v
		}
		cfg.Placement = pl
	}

	// Limits.
	if limObj, ok := w["limits"].(map[string]any); ok {
		if v, ok := getInt(limObj, "cpuMs", "cpu_ms"); ok {
			cfg.Limits = &LimitsConfig{CPUMs: v}
		}
	}

	// Env bindings (sorted keys for deterministic output).
	if envObj, ok := w["env"].(map[string]any); ok {
		keys := make([]string, 0, len(envObj))
		for k := range envObj {
			keys = append(keys, k)
		}
		slices.Sort(keys)

		for _, name := range keys {
			rawVal := envObj[name]
			m, ok := rawVal.(map[string]any)
			if !ok {
				if s, isStr := rawVal.(string); isStr {
					if cfg.Vars == nil {
						cfg.Vars = make(map[string]string)
					}
					cfg.Vars[name] = s
				}
				continue
			}
			bType, _ := m["__binding"].(string)
			switch bType {
			case "text":
				val, _ := m["value"].(string)
				if cfg.Vars == nil {
					cfg.Vars = make(map[string]string)
				}
				cfg.Vars[name] = val
			case "json":
				if cfg.JSONVars == nil {
					cfg.JSONVars = make(map[string]any)
				}
				cfg.JSONVars[name] = m["value"]
			case "secret":
				cfg.Secrets = append(cfg.Secrets, name)
			case "assets":
				if cfg.Assets == nil {
					cfg.Assets = &AssetsConfig{}
				}
				cfg.Assets.Binding = name
			case "send-email":
				b := SendEmailBinding{Name: name}
				if v, ok := getString(m, "destinationAddress", "destination_address"); ok {
					b.DestinationAddress = v
				}
				if v, ok := getStringSlice(m, "allowedDestinationAddresses", "allowed_destination_addresses"); ok {
					b.AllowedDestinationAddresses = v
				}
				if v, ok := getStringSlice(m, "allowedSenderAddresses", "allowed_sender_addresses"); ok {
					b.AllowedSenderAddresses = v
				}
				cfg.SendEmail = append(cfg.SendEmail, b)
			case "durable-object":
				className, _ := getString(m, "exportName", "className", "class_name")
				scriptName, _ := getString(m, "worker", "scriptName", "script_name")
				envName, _ := getString(m, "environment")
				cfg.DurableObjects = append(cfg.DurableObjects, DurableObjectBinding{
					Name:        name,
					ClassName:   className,
					ScriptName:  scriptName,
					Environment: envName,
				})
			case "rate-limit":
				nsID, _ := getString(m, "namespace", "namespaceId", "namespace_id")
				scope, _ := getString(m, "scope")
				rl := RateLimitBinding{
					Name:        name,
					NamespaceID: nsID,
					Scope:       scope,
				}
				if simple, ok := m["simple"].(map[string]any); ok {
					if lim, ok := getInt(simple, "limit"); ok {
						rl.Simple.Limit = lim
					}
					if per, ok := getInt(simple, "period"); ok {
						rl.Simple.Period = per
					}
				}
				cfg.RateLimits = append(cfg.RateLimits, rl)
			case "d1":
				dbName, _ := getString(m, "name", "databaseName", "database_name")
				dbID, _ := getString(m, "id", "databaseId", "database_id")
				juris, _ := getString(m, "jurisdiction")
				cfg.D1Databases = append(cfg.D1Databases, D1Binding{
					Binding:      name,
					DatabaseName: dbName,
					DatabaseID:   dbID,
					Jurisdiction: juris,
				})
			case "r2":
				bucket, _ := getString(m, "bucketName", "bucket_name", "bucket", "name")
				juris, _ := getString(m, "jurisdiction")
				cfg.R2Buckets = append(cfg.R2Buckets, R2Binding{
					Binding:      name,
					BucketName:   bucket,
					Jurisdiction: juris,
				})
			case "kv":
				id, _ := getString(m, "id", "namespaceId", "namespace_id")
				cfg.KVNamespaces = append(cfg.KVNamespaces, KVBinding{
					Binding: name,
					ID:      id,
				})
			case "images":
				cfg.Images = &ImagesBinding{Binding: name}
			case "service":
				svc, _ := getString(m, "worker", "service")
				ep, _ := getString(m, "entrypoint")
				envName, _ := getString(m, "environment")
				cfg.Services = append(cfg.Services, ServiceBinding{
					Binding:     name,
					Service:     svc,
					Entrypoint:  ep,
					Environment: envName,
				})
			default:
				return nil, fmt.Errorf("unsupported binding type %q for env.%s", bType, name)
			}
		}
	}

	// Exports (e.g. Durable Object SQLite exports).
	if expObj, ok := w["exports"].(map[string]any); ok && len(expObj) > 0 {
		cfg.Exports = make(map[string]ExportConfig, len(expObj))
		for name, rawExp := range expObj {
			m, ok := rawExp.(map[string]any)
			if !ok {
				continue
			}
			expType, _ := getString(m, "type")
			storage, _ := getString(m, "storage")
			state, _ := getString(m, "state")
			cfg.Exports[name] = ExportConfig{
				Type:    expType,
				Storage: storage,
				State:   state,
			}
		}
	}

	return cfg, nil
}

func parseAnyRunWorkerFirst(v any) (*RunWorkerFirst, error) {
	switch x := v.(type) {
	case bool:
		return RunWorkerFirstBool(x), nil
	case []any:
		patterns := make([]string, 0, len(x))
		for _, elem := range x {
			s, ok := elem.(string)
			if !ok {
				return nil, fmt.Errorf("assets.runWorkerFirst elements must be strings, got %T", elem)
			}
			patterns = append(patterns, s)
		}
		return RunWorkerFirstPatterns(patterns), nil
	default:
		return nil, fmt.Errorf("assets.runWorkerFirst must be a boolean or string array, got %T", v)
	}
}

func getString(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				return s, true
			}
		}
	}
	return "", false
}

func getBool(m map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if b, ok := v.(bool); ok {
				return b, true
			}
		}
	}
	return false, false
}

func getFloat(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if f, ok := v.(float64); ok {
				return f, true
			}
		}
	}
	return 0, false
}

func getInt(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return int(n), true
			case int:
				return n, true
			}
		}
	}
	return 0, false
}

func getStringSlice(m map[string]any, keys ...string) ([]string, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			arr, ok := v.([]any)
			if !ok {
				continue
			}
			out := make([]string, 0, len(arr))
			for _, elem := range arr {
				if s, ok := elem.(string); ok {
					out = append(out, s)
				}
			}
			return out, true
		}
	}
	return nil, false
}

// =============================================================================
// Pure-Go TypeScript/JavaScript Expression Lexer, Parser & Evaluator
// =============================================================================

type tsUndefinedType struct{}

var tsUndefined = tsUndefinedType{}

type tsFunc func(args []any) (any, error)

type tsTokKind int

const (
	tokEOF tsTokKind = iota
	tokIdent
	tokString
	tokTemplate // simple or interpolated backtick template literal
	tokNumber
	tokLBrace   // {
	tokRBrace   // }
	tokLBrack   // [
	tokRBrack   // ]
	tokLParen   // (
	tokRParen   // )
	tokColon    // :
	tokComma    // ,
	tokSemi     // ;
	tokDot      // .
	tokOptChain // ?.
	tokSpread   // ...
	tokArrow    // =>
	tokQuestion // ?
	tokNullish  // ??
	tokOr       // ||
	tokAnd      // &&
	tokEqStrict // ===
	tokNeStrict // !==
	tokEq       // ==
	tokNe       // !=
	tokAssign   // =
	tokBang     // !
	tokPlus     // +
	tokMinus    // -
	tokStar     // *
	tokSlash    // /
	tokLT       // <
	tokGT       // >
	tokLE       // <=
	tokGE       // >=
)

type tsToken struct {
	kind tsTokKind
	val  string
	line int
}

type tsLexer struct {
	src  string
	pos  int
	line int
}

func lexTS(src string) ([]tsToken, error) {
	l := &tsLexer{src: src, line: 1}
	var toks []tsToken
	for {
		tok, err := l.next()
		if err != nil {
			return nil, err
		}
		toks = append(toks, tok)
		if tok.kind == tokEOF {
			return toks, nil
		}
	}
}

func (l *tsLexer) skipWSAndComments() error {
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == ' ' || c == '\t' || c == '\r' {
			l.pos++
			continue
		}
		if c == '\n' {
			l.pos++
			l.line++
			continue
		}
		if c == '/' && l.pos+1 < len(l.src) {
			if l.src[l.pos+1] == '/' {
				l.pos += 2
				for l.pos < len(l.src) && l.src[l.pos] != '\n' {
					l.pos++
				}
				continue
			}
			if l.src[l.pos+1] == '*' {
				startLine := l.line
				l.pos += 2
				closed := false
				for l.pos+1 < len(l.src) {
					if l.src[l.pos] == '*' && l.src[l.pos+1] == '/' {
						l.pos += 2
						closed = true
						break
					}
					if l.src[l.pos] == '\n' {
						l.line++
					}
					l.pos++
				}
				if !closed {
					return fmt.Errorf("line %d: unterminated block comment", startLine)
				}
				continue
			}
		}
		break
	}
	return nil
}

func (l *tsLexer) next() (tsToken, error) {
	if err := l.skipWSAndComments(); err != nil {
		return tsToken{}, err
	}
	if l.pos >= len(l.src) {
		return tsToken{kind: tokEOF, line: l.line}, nil
	}
	line := l.line
	c := l.src[l.pos]

	// Strings.
	if c == '"' || c == '\'' {
		s, err := l.readString(c)
		if err != nil {
			return tsToken{}, err
		}
		return tsToken{kind: tokString, val: s, line: line}, nil
	}
	if c == '`' {
		s, err := l.readRawTemplate()
		if err != nil {
			return tsToken{}, err
		}
		return tsToken{kind: tokTemplate, val: s, line: line}, nil
	}

	// Numbers.
	if (c >= '0' && c <= '9') || (c == '.' && l.pos+1 < len(l.src) && l.src[l.pos+1] >= '0' && l.src[l.pos+1] <= '9') {
		return l.readNumber(), nil
	}

	// Identifiers.
	if isIdentStart(c) {
		start := l.pos
		l.pos++
		for l.pos < len(l.src) && isIdentPart(l.src[l.pos]) {
			l.pos++
		}
		return tsToken{kind: tokIdent, val: l.src[start:l.pos], line: line}, nil
	}

	// Multi-char operators.
	rem := l.src[l.pos:]
	switch {
	case strings.HasPrefix(rem, "..."):
		l.pos += 3
		return tsToken{kind: tokSpread, val: "...", line: line}, nil
	case strings.HasPrefix(rem, "==="):
		l.pos += 3
		return tsToken{kind: tokEqStrict, val: "===", line: line}, nil
	case strings.HasPrefix(rem, "!=="):
		l.pos += 3
		return tsToken{kind: tokNeStrict, val: "!==", line: line}, nil
	case strings.HasPrefix(rem, "=="):
		l.pos += 2
		return tsToken{kind: tokEq, val: "==", line: line}, nil
	case strings.HasPrefix(rem, "!="):
		l.pos += 2
		return tsToken{kind: tokNe, val: "!=", line: line}, nil
	case strings.HasPrefix(rem, "=>"):
		l.pos += 2
		return tsToken{kind: tokArrow, val: "=>", line: line}, nil
	case strings.HasPrefix(rem, "?."):
		l.pos += 2
		return tsToken{kind: tokOptChain, val: "?.", line: line}, nil
	case strings.HasPrefix(rem, "??"):
		l.pos += 2
		return tsToken{kind: tokNullish, val: "??", line: line}, nil
	case strings.HasPrefix(rem, "||"):
		l.pos += 2
		return tsToken{kind: tokOr, val: "||", line: line}, nil
	case strings.HasPrefix(rem, "&&"):
		l.pos += 2
		return tsToken{kind: tokAnd, val: "&&", line: line}, nil
	case strings.HasPrefix(rem, "<="):
		l.pos += 2
		return tsToken{kind: tokLE, val: "<=", line: line}, nil
	case strings.HasPrefix(rem, ">="):
		l.pos += 2
		return tsToken{kind: tokGE, val: ">=", line: line}, nil
	}

	// Single-char tokens.
	l.pos++
	switch c {
	case '{':
		return tsToken{kind: tokLBrace, val: "{", line: line}, nil
	case '}':
		return tsToken{kind: tokRBrace, val: "}", line: line}, nil
	case '[':
		return tsToken{kind: tokLBrack, val: "[", line: line}, nil
	case ']':
		return tsToken{kind: tokRBrack, val: "]", line: line}, nil
	case '(':
		return tsToken{kind: tokLParen, val: "(", line: line}, nil
	case ')':
		return tsToken{kind: tokRParen, val: ")", line: line}, nil
	case ':':
		return tsToken{kind: tokColon, val: ":", line: line}, nil
	case ',':
		return tsToken{kind: tokComma, val: ",", line: line}, nil
	case ';':
		return tsToken{kind: tokSemi, val: ";", line: line}, nil
	case '.':
		return tsToken{kind: tokDot, val: ".", line: line}, nil
	case '?':
		return tsToken{kind: tokQuestion, val: "?", line: line}, nil
	case '=':
		return tsToken{kind: tokAssign, val: "=", line: line}, nil
	case '!':
		return tsToken{kind: tokBang, val: "!", line: line}, nil
	case '+':
		return tsToken{kind: tokPlus, val: "+", line: line}, nil
	case '-':
		return tsToken{kind: tokMinus, val: "-", line: line}, nil
	case '*':
		return tsToken{kind: tokStar, val: "*", line: line}, nil
	case '/':
		return tsToken{kind: tokSlash, val: "/", line: line}, nil
	case '<':
		return tsToken{kind: tokLT, val: "<", line: line}, nil
	case '>':
		return tsToken{kind: tokGT, val: ">", line: line}, nil
	default:
		return tsToken{}, fmt.Errorf("line %d: unexpected character %q", line, c)
	}
}

func (l *tsLexer) readString(quote byte) (string, error) {
	startLine := l.line
	l.pos++ // skip opening quote
	var sb strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		l.pos++
		if c == quote {
			return sb.String(), nil
		}
		if c == '\n' {
			return "", fmt.Errorf("line %d: unterminated string literal", startLine)
		}
		if c == '\\' {
			if err := l.readEscape(&sb); err != nil {
				return "", fmt.Errorf("line %d: %w", l.line, err)
			}
			continue
		}
		sb.WriteByte(c)
	}
	return "", fmt.Errorf("line %d: unterminated string literal", startLine)
}

func (l *tsLexer) readRawTemplate() (string, error) {
	startLine := l.line
	l.pos++ // skip opening backtick
	start := l.pos
	depth := 0
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == '\n' {
			l.line++
		}
		if c == '\\' && l.pos+1 < len(l.src) {
			l.pos += 2
			continue
		}
		if c == '$' && l.pos+1 < len(l.src) && l.src[l.pos+1] == '{' {
			depth++
			l.pos += 2
			continue
		}
		if depth > 0 {
			if c == '{' {
				depth++
			} else if c == '}' {
				depth--
			}
			l.pos++
			continue
		}
		if c == '`' {
			raw := l.src[start:l.pos]
			l.pos++
			return raw, nil
		}
		l.pos++
	}
	return "", fmt.Errorf("line %d: unterminated template literal", startLine)
}

func (l *tsLexer) readEscape(sb *strings.Builder) error {
	if l.pos >= len(l.src) {
		return errors.New("unterminated escape sequence")
	}
	esc := l.src[l.pos]
	l.pos++
	switch esc {
	case 'n':
		sb.WriteByte('\n')
	case 'r':
		sb.WriteByte('\r')
	case 't':
		sb.WriteByte('\t')
	case '\\':
		sb.WriteByte('\\')
	case '"':
		sb.WriteByte('"')
	case '\'':
		sb.WriteByte('\'')
	case '`':
		sb.WriteByte('`')
	case '0':
		sb.WriteByte(0)
	case 'u':
		if l.pos < len(l.src) && l.src[l.pos] == '{' {
			end := strings.IndexByte(l.src[l.pos+1:], '}')
			if end < 0 {
				return errors.New("unterminated unicode escape")
			}
			hexStr := l.src[l.pos+1 : l.pos+1+end]
			l.pos += end + 2
			v, err := strconv.ParseInt(hexStr, 16, 32)
			if err != nil {
				return err
			}
			sb.WriteRune(rune(v))
		} else if l.pos+4 <= len(l.src) {
			hexStr := l.src[l.pos : l.pos+4]
			l.pos += 4
			v, err := strconv.ParseInt(hexStr, 16, 32)
			if err != nil {
				return err
			}
			sb.WriteRune(rune(v))
		} else {
			return errors.New("short unicode escape")
		}
	case 'x':
		if l.pos+2 > len(l.src) {
			return errors.New("short hex escape")
		}
		hexStr := l.src[l.pos : l.pos+2]
		l.pos += 2
		v, err := strconv.ParseInt(hexStr, 16, 32)
		if err != nil {
			return err
		}
		sb.WriteByte(byte(v))
	default:
		sb.WriteByte(esc)
	}
	return nil
}

func (l *tsLexer) readNumber() tsToken {
	line := l.line
	start := l.pos
	if l.src[l.pos] == '0' && l.pos+1 < len(l.src) && (l.src[l.pos+1] == 'x' || l.src[l.pos+1] == 'X') {
		l.pos += 2
		for l.pos < len(l.src) && (isHexDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
			l.pos++
		}
		return tsToken{kind: tokNumber, val: l.src[start:l.pos], line: line}
	}
	for l.pos < len(l.src) && ((l.src[l.pos] >= '0' && l.src[l.pos] <= '9') || l.src[l.pos] == '_') {
		l.pos++
	}
	if l.pos < len(l.src) && l.src[l.pos] == '.' {
		l.pos++
		for l.pos < len(l.src) && ((l.src[l.pos] >= '0' && l.src[l.pos] <= '9') || l.src[l.pos] == '_') {
			l.pos++
		}
	}
	if l.pos < len(l.src) && (l.src[l.pos] == 'e' || l.src[l.pos] == 'E') {
		l.pos++
		if l.pos < len(l.src) && (l.src[l.pos] == '+' || l.src[l.pos] == '-') {
			l.pos++
		}
		for l.pos < len(l.src) && ((l.src[l.pos] >= '0' && l.src[l.pos] <= '9') || l.src[l.pos] == '_') {
			l.pos++
		}
	}
	return tsToken{kind: tokNumber, val: l.src[start:l.pos], line: line}
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// =============================================================================
// Parser & Evaluator
// =============================================================================

type tsParser struct {
	toks []tsToken
	pos  int
	env  map[string]any
	opts LoadOptions
}

func evalTSModule(src string, opts LoadOptions) (any, error) {
	toks, err := lexTS(src)
	if err != nil {
		return nil, err
	}
	p := &tsParser{
		toks: toks,
		env:  builtinCFEnv(opts),
		opts: opts,
	}
	var exported any
	hasExport := false

	for p.cur().kind != tokEOF {
		if p.cur().kind == tokSemi {
			p.pos++
			continue
		}
		if p.cur().kind == tokIdent {
			switch p.cur().val {
			case "import":
				if err := p.parseImport(); err != nil {
					return nil, err
				}
				continue
			case "type", "interface":
				p.skipTypeDecl()
				continue
			case "const", "let", "var":
				if err := p.parseVarDecl(); err != nil {
					return nil, err
				}
				continue
			case "export":
				p.pos++
				if p.cur().kind == tokIdent && p.cur().val == "default" {
					p.pos++
					v, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					if fn, ok := v.(tsFunc); ok {
						v, err = fn([]any{makeConfigContext(opts)})
						if err != nil {
							return nil, err
						}
					}
					exported = v
					hasExport = true
					p.match(tokSemi)
					continue
				}
				// Named export like `export const foo = ...;` or `export type ...`.
				if p.cur().kind == tokIdent && (p.cur().val == "const" || p.cur().val == "let" || p.cur().val == "var") {
					if err := p.parseVarDecl(); err != nil {
						return nil, err
					}
					continue
				}
				if p.cur().kind == tokIdent && (p.cur().val == "type" || p.cur().val == "interface") {
					p.skipTypeDecl()
					continue
				}
				return nil, fmt.Errorf("line %d: unsupported export statement %q", p.cur().line, p.cur().val)
			}
		}
		// Standalone expression statement.
		if _, err := p.parseExpr(); err != nil {
			return nil, err
		}
		p.match(tokSemi)
	}

	if !hasExport {
		return nil, errors.New("module has no `export default` statement")
	}
	return exported, nil
}

func makeConfigContext(opts LoadOptions) map[string]any {
	var mode any = tsUndefined
	if opts.Mode != "" {
		mode = opts.Mode
	}
	return map[string]any{
		"mode":      mode,
		"isPreview": opts.IsPreview,
	}
}

func builtinCFEnv(opts LoadOptions) map[string]any {
	ctx := makeConfigContext(opts)

	identityOrCall := tsFunc(func(args []any) (any, error) {
		if len(args) == 0 {
			return map[string]any{}, nil
		}
		if fn, ok := args[0].(tsFunc); ok {
			return fn([]any{ctx})
		}
		return args[0], nil
	})

	bindingObj := func(kind string) tsFunc {
		return func(args []any) (any, error) {
			out := map[string]any{"__binding": kind}
			if len(args) > 0 {
				if m, ok := args[0].(map[string]any); ok {
					for k, v := range m {
						out[k] = v
					}
				}
			}
			return out, nil
		}
	}

	bindingsNS := map[string]any{
		"text": tsFunc(func(args []any) (any, error) {
			var val string
			if len(args) > 0 && args[0] != nil && args[0] != tsUndefined {
				val = fmt.Sprint(args[0])
			}
			return map[string]any{"__binding": "text", "value": val}, nil
		}),
		"json": tsFunc(func(args []any) (any, error) {
			var val any
			if len(args) > 0 {
				val = args[0]
			}
			return map[string]any{"__binding": "json", "value": val}, nil
		}),
		"secret":        bindingObj("secret"),
		"assets":        bindingObj("assets"),
		"sendEmail":     bindingObj("send-email"),
		"durableObject": bindingObj("durable-object"),
		"rateLimit":     bindingObj("rate-limit"),
		"d1":            bindingObj("d1"),
		"r2":            bindingObj("r2"),
		"kv":            bindingObj("kv"),
		"images":        bindingObj("images"),
		"service":       bindingObj("service"),
	}

	exportObj := func(kind string) tsFunc {
		return func(args []any) (any, error) {
			out := map[string]any{"type": kind}
			if len(args) > 0 {
				if m, ok := args[0].(map[string]any); ok {
					for k, v := range m {
						out[k] = v
					}
				}
			}
			return out, nil
		}
	}

	exportsNS := map[string]any{
		"durableObject": exportObj("durable-object"),
		"workflow":      exportObj("workflow"),
		"worker":        exportObj("worker"),
	}

	triggersNS := map[string]any{
		"fetch": tsFunc(func(args []any) (any, error) {
			out := map[string]any{"type": "fetch"}
			if len(args) > 0 {
				switch a := args[0].(type) {
				case string:
					out["pattern"] = a
				case map[string]any:
					for k, v := range a {
						out[k] = v
					}
				}
			}
			return out, nil
		}),
		"cron": tsFunc(func(args []any) (any, error) {
			out := map[string]any{"type": "cron"}
			if len(args) > 0 {
				switch a := args[0].(type) {
				case string:
					out["cron"] = a
				case map[string]any:
					for k, v := range a {
						out[k] = v
					}
				}
			}
			return out, nil
		}),
		"schedule": tsFunc(func(args []any) (any, error) {
			out := map[string]any{"type": "cron"}
			if len(args) > 0 {
				switch a := args[0].(type) {
				case string:
					out["cron"] = a
				case map[string]any:
					for k, v := range a {
						out[k] = v
					}
				}
			}
			return out, nil
		}),
	}

	return map[string]any{
		"defineConfig":         identityOrCall,
		"defineWranglerConfig": identityOrCall,
		"bindings":             bindingsNS,
		"exports":              exportsNS,
		"triggers":             triggersNS,
	}
}

func (p *tsParser) cur() tsToken {
	if p.pos >= len(p.toks) {
		return tsToken{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *tsParser) peek(offset int) tsToken {
	idx := p.pos + offset
	if idx < 0 || idx >= len(p.toks) {
		return tsToken{kind: tokEOF}
	}
	return p.toks[idx]
}

func (p *tsParser) match(kind tsTokKind) bool {
	if p.cur().kind == kind {
		p.pos++
		return true
	}
	return false
}

func (p *tsParser) expect(kind tsTokKind) (tsToken, error) {
	t := p.cur()
	if t.kind != kind {
		return tsToken{}, fmt.Errorf("line %d: unexpected token %q", t.line, t.val)
	}
	p.pos++
	return t, nil
}

func (p *tsParser) parseImport() error {
	p.pos++ // consume 'import'
	// Side-effect import: import "...";
	if p.cur().kind == tokString {
		p.pos++
		p.match(tokSemi)
		return nil
	}
	// Type-only import: import type ...
	if p.cur().kind == tokIdent && p.cur().val == "type" {
		p.pos++
	}
	var aliases [][2]string
	for p.cur().kind != tokEOF {
		if p.cur().kind == tokLBrace {
			p.pos++
			for p.cur().kind != tokEOF && p.cur().kind != tokRBrace {
				if p.cur().kind == tokIdent && p.cur().val == "type" && p.peek(1).kind == tokIdent {
					p.pos++
				}
				orig := p.cur().val
				p.pos++
				local := orig
				if p.cur().kind == tokIdent && p.cur().val == "as" {
					p.pos++
					local = p.cur().val
					p.pos++
				}
				aliases = append(aliases, [2]string{orig, local})
				p.match(tokComma)
			}
			p.match(tokRBrace)
		} else if p.cur().kind == tokIdent && p.cur().val == "from" {
			p.pos++
			if p.cur().kind == tokString {
				p.pos++
			}
			break
		} else if p.cur().kind == tokSemi {
			break
		} else {
			p.pos++
		}
	}
	p.match(tokSemi)
	for _, a := range aliases {
		if a[0] != a[1] {
			if val, ok := p.env[a[0]]; ok {
				p.env[a[1]] = val
			}
		}
	}
	return nil
}

func (p *tsParser) skipTypeDecl() {
	p.pos++ // skip 'type' or 'interface'
	depth := 0
	for p.cur().kind != tokEOF {
		switch p.cur().kind {
		case tokLBrace:
			depth++
			p.pos++
		case tokRBrace:
			depth--
			p.pos++
			if depth <= 0 {
				p.match(tokSemi)
				return
			}
		case tokSemi:
			p.pos++
			if depth == 0 {
				return
			}
		default:
			p.pos++
		}
	}
}

func (p *tsParser) parseVarDecl() error {
	p.pos++ // consume const/let/var
	nameTok, err := p.expect(tokIdent)
	if err != nil {
		return err
	}
	// Optional TypeScript type annotation `: Type` before `=`.
	if p.cur().kind == tokColon {
		p.skipTypeUntil(tokAssign)
	}
	if _, err := p.expect(tokAssign); err != nil {
		return err
	}
	val, err := p.parseExpr()
	if err != nil {
		return err
	}
	p.env[nameTok.val] = val
	p.match(tokSemi)
	return nil
}

func (p *tsParser) skipTypeUntil(stop tsTokKind) {
	depth := 0
	for p.cur().kind != tokEOF {
		k := p.cur().kind
		if depth == 0 && k == stop {
			return
		}
		if k == tokLParen || k == tokLBrace || k == tokLBrack || k == tokLT {
			depth++
		} else if k == tokRParen || k == tokRBrace || k == tokRBrack || k == tokGT {
			if depth > 0 {
				depth--
			}
		}
		p.pos++
	}
}

func (p *tsParser) parseExpr() (any, error) {
	// Check for arrow function: [async] (params) => body  OR  [async] ident => body.
	if fn, ok, err := p.tryParseArrowFunc(); ok || err != nil {
		return fn, err
	}
	val, err := p.parseTernary()
	if err != nil {
		return nil, err
	}
	// Skip TypeScript `as Type` or `satisfies Type`.
	for p.cur().kind == tokIdent && (p.cur().val == "as" || p.cur().val == "satisfies") {
		p.pos++
		p.skipTypeExpr()
	}
	return val, nil
}

func (p *tsParser) skipTypeExpr() {
	depth := 0
	for p.cur().kind != tokEOF {
		k := p.cur().kind
		if depth == 0 && (k == tokComma || k == tokSemi || k == tokRParen || k == tokRBrace || k == tokRBrack || k == tokColon || k == tokQuestion) {
			return
		}
		if k == tokLParen || k == tokLBrace || k == tokLBrack || k == tokLT {
			depth++
		} else if k == tokRParen || k == tokRBrace || k == tokRBrack || k == tokGT {
			if depth == 0 {
				return
			}
			depth--
		}
		p.pos++
	}
}

type arrowParam struct {
	ident        string
	destructured []destructuredKey
}

type destructuredKey struct {
	key     string
	local   string
	hasDef  bool
	defExpr []tsToken
}

func (p *tsParser) tryParseArrowFunc() (tsFunc, bool, error) {
	saved := p.pos
	if p.cur().kind == tokIdent && p.cur().val == "async" {
		p.pos++
	}

	var params []arrowParam
	if p.cur().kind == tokIdent && p.peek(1).kind == tokArrow {
		params = append(params, arrowParam{ident: p.cur().val})
		p.pos += 2 // consume ident and '=>'
	} else if p.cur().kind == tokLParen {
		// Scan ahead to see if matching ')' is followed by optional ': ReturnType' and '=>'.
		rparen := p.findMatching(p.pos, tokLParen, tokRParen)
		if rparen < 0 {
			p.pos = saved
			return nil, false, nil
		}
		after := rparen + 1
		if after < len(p.toks) && p.toks[after].kind == tokColon {
			// Skip return type annotation until '=>'.
			depth := 0
			for after < len(p.toks) {
				tk := p.toks[after].kind
				if depth == 0 && tk == tokArrow {
					break
				}
				if tk == tokLParen || tk == tokLBrace || tk == tokLBrack || tk == tokLT {
					depth++
				} else if tk == tokRParen || tk == tokRBrace || tk == tokRBrack || tk == tokGT {
					depth--
				}
				after++
			}
		}
		if after >= len(p.toks) || p.toks[after].kind != tokArrow {
			p.pos = saved
			return nil, false, nil
		}

		// Parse parameters between ( and rparen.
		p.pos++ // skip '('
		for p.pos < rparen {
			if p.cur().kind == tokLBrace {
				p.pos++ // skip '{'
				var keys []destructuredKey
				for p.pos < rparen && p.cur().kind != tokRBrace {
					if p.cur().kind == tokIdent {
						k := p.cur().val
						p.pos++
						local := k
						if p.cur().kind == tokColon {
							p.pos++
							if p.cur().kind == tokIdent {
								local = p.cur().val
								p.pos++
							}
						}
						dk := destructuredKey{key: k, local: local}
						if p.cur().kind == tokAssign {
							p.pos++
							start := p.pos
							depth := 0
							for p.pos < rparen {
								tk := p.cur().kind
								if depth == 0 && (tk == tokComma || tk == tokRBrace) {
									break
								}
								if tk == tokLParen || tk == tokLBrace || tk == tokLBrack {
									depth++
								} else if tk == tokRParen || tk == tokRBrace || tk == tokRBrack {
									depth--
								}
								p.pos++
							}
							dk.hasDef = true
							dk.defExpr = p.toks[start:p.pos]
						}
						keys = append(keys, dk)
					}
					p.match(tokComma)
				}
				p.match(tokRBrace)
				// Skip optional type annotation `: ConfigContext`.
				if p.pos < rparen && p.cur().kind == tokColon {
					p.skipParamType(rparen)
				}
				// Skip optional default `= {}`.
				if p.pos < rparen && p.cur().kind == tokAssign {
					p.skipParamType(rparen)
				}
				params = append(params, arrowParam{destructured: keys})
			} else if p.cur().kind == tokIdent {
				name := p.cur().val
				p.pos++
				if p.pos < rparen && p.cur().kind == tokQuestion {
					p.pos++
				}
				if p.pos < rparen && p.cur().kind == tokColon {
					p.skipParamType(rparen)
				}
				params = append(params, arrowParam{ident: name})
			} else {
				p.pos++
			}
			p.match(tokComma)
		}
		p.pos = after + 1 // move past '=>'
	} else {
		p.pos = saved
		return nil, false, nil
	}

	// Capture body tokens (block or expression) without evaluating eagerly,
	// so the function executes with its runtime arguments.
	bodyStart := p.pos
	isBlock := p.cur().kind == tokLBrace
	var bodyEnd int
	if isBlock {
		rbrace := p.findMatching(p.pos, tokLBrace, tokRBrace)
		if rbrace < 0 {
			return nil, true, fmt.Errorf("line %d: unterminated arrow function block", p.cur().line)
		}
		bodyEnd = rbrace + 1
		p.pos = bodyEnd
	} else {
		bodyEnd = p.scanExprEnd()
		p.pos = bodyEnd
	}

	capturedBody := slices.Clone(p.toks[bodyStart:bodyEnd])
	capturedBody = append(capturedBody, tsToken{kind: tokEOF})
	capturedEnv := make(map[string]any, len(p.env))
	for k, v := range p.env {
		capturedEnv[k] = v
	}
	opts := p.opts

	fn := tsFunc(func(args []any) (any, error) {
		callEnv := make(map[string]any, len(capturedEnv)+len(params)*2)
		for k, v := range capturedEnv {
			callEnv[k] = v
		}
		for i, param := range params {
			var arg any = tsUndefined
			if i < len(args) {
				arg = args[i]
			}
			if param.ident != "" {
				callEnv[param.ident] = arg
			}
			if len(param.destructured) > 0 {
				m, _ := arg.(map[string]any)
				for _, dk := range param.destructured {
					v, ok := m[dk.key]
					if !ok || v == tsUndefined {
						if dk.hasDef {
							dp := &tsParser{toks: append(slices.Clone(dk.defExpr), tsToken{kind: tokEOF}), env: callEnv, opts: opts}
							dv, err := dp.parseExpr()
							if err != nil {
								return nil, err
							}
							v = dv
						} else {
							v = tsUndefined
						}
					}
					callEnv[dk.local] = v
				}
			}
		}

		bp := &tsParser{toks: capturedBody, env: callEnv, opts: opts}
		if !isBlock {
			return bp.parseExpr()
		}
		bp.pos++ // skip '{'
		for bp.cur().kind != tokEOF && bp.cur().kind != tokRBrace {
			if bp.cur().kind == tokSemi {
				bp.pos++
				continue
			}
			if bp.cur().kind == tokIdent {
				switch bp.cur().val {
				case "const", "let", "var":
					if err := bp.parseVarDecl(); err != nil {
						return nil, err
					}
					continue
				case "return":
					bp.pos++
					if bp.cur().kind == tokSemi || bp.cur().kind == tokRBrace {
						return tsUndefined, nil
					}
					return bp.parseExpr()
				}
			}
			if _, err := bp.parseExpr(); err != nil {
				return nil, err
			}
			bp.match(tokSemi)
		}
		return tsUndefined, nil
	})
	return fn, true, nil
}

func (p *tsParser) skipParamType(limit int) {
	depth := 0
	for p.pos < limit {
		tk := p.cur().kind
		if depth == 0 && tk == tokComma {
			return
		}
		if tk == tokLParen || tk == tokLBrace || tk == tokLBrack || tk == tokLT {
			depth++
		} else if tk == tokRParen || tk == tokRBrace || tk == tokRBrack || tk == tokGT {
			if depth > 0 {
				depth--
			}
		}
		p.pos++
	}
}

func (p *tsParser) findMatching(start int, open, close tsTokKind) int {
	depth := 0
	for i := start; i < len(p.toks); i++ {
		if p.toks[i].kind == open {
			depth++
		} else if p.toks[i].kind == close {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func (p *tsParser) scanExprEnd() int {
	depth := 0
	i := p.pos
	for i < len(p.toks) {
		k := p.toks[i].kind
		if k == tokEOF {
			return i
		}
		if depth == 0 && (k == tokComma || k == tokSemi || k == tokRParen || k == tokRBrace || k == tokRBrack) {
			return i
		}
		if k == tokLParen || k == tokLBrace || k == tokLBrack {
			depth++
		} else if k == tokRParen || k == tokRBrace || k == tokRBrack {
			depth--
		}
		i++
	}
	return i
}

func (p *tsParser) parseTernary() (any, error) {
	cond, err := p.parseNullishOr()
	if err != nil {
		return nil, err
	}
	if p.match(tokQuestion) {
		thenVal, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tokColon); err != nil {
			return nil, err
		}
		elseVal, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if isTruthy(cond) {
			return thenVal, nil
		}
		return elseVal, nil
	}
	return cond, nil
}

func (p *tsParser) parseNullishOr() (any, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.cur().kind == tokOr || p.cur().kind == tokNullish {
		op := p.cur().kind
		p.pos++
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		if op == tokNullish {
			if left == nil || left == tsUndefined {
				left = right
			}
		} else {
			if !isTruthy(left) {
				left = right
			}
		}
	}
	return left, nil
}

func (p *tsParser) parseAnd() (any, error) {
	left, err := p.parseEquality()
	if err != nil {
		return nil, err
	}
	for p.match(tokAnd) {
		right, err := p.parseEquality()
		if err != nil {
			return nil, err
		}
		if isTruthy(left) {
			left = right
		}
	}
	return left, nil
}

func (p *tsParser) parseEquality() (any, error) {
	left, err := p.parseAdditive()
	if err != nil {
		return nil, err
	}
	for {
		switch p.cur().kind {
		case tokEqStrict, tokEq:
			p.pos++
			right, err := p.parseAdditive()
			if err != nil {
				return nil, err
			}
			left = tsEqual(left, right)
		case tokNeStrict, tokNe:
			p.pos++
			right, err := p.parseAdditive()
			if err != nil {
				return nil, err
			}
			left = !tsEqual(left, right)
		default:
			return left, nil
		}
	}
}

func (p *tsParser) parseAdditive() (any, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.cur().kind == tokPlus || p.cur().kind == tokMinus {
		op := p.cur().kind
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		if op == tokPlus {
			if ls, ok := left.(string); ok {
				left = ls + tsToString(right)
			} else if rs, ok := right.(string); ok {
				left = tsToString(left) + rs
			} else {
				lf, _ := left.(float64)
				rf, _ := right.(float64)
				left = lf + rf
			}
		} else {
			lf, _ := left.(float64)
			rf, _ := right.(float64)
			left = lf - rf
		}
	}
	return left, nil
}

func (p *tsParser) parseUnary() (any, error) {
	switch p.cur().kind {
	case tokBang:
		p.pos++
		v, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return !isTruthy(v), nil
	case tokMinus:
		p.pos++
		v, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		if f, ok := v.(float64); ok {
			return -f, nil
		}
		return math.NaN(), nil
	case tokPlus:
		p.pos++
		return p.parseUnary()
	case tokIdent:
		if p.cur().val == "typeof" {
			p.pos++
			v, err := p.parseUnary()
			if err != nil {
				return nil, err
			}
			return tsTypeOf(v), nil
		}
		if p.cur().val == "void" {
			p.pos++
			if _, err := p.parseUnary(); err != nil {
				return nil, err
			}
			return tsUndefined, nil
		}
	}
	return p.parsePostfix()
}

func (p *tsParser) parsePostfix() (any, error) {
	val, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch p.cur().kind {
		case tokDot, tokOptChain:
			opt := p.cur().kind == tokOptChain
			p.pos++
			propTok, err := p.expect(tokIdent)
			if err != nil {
				return nil, err
			}
			if val == nil || val == tsUndefined {
				if opt {
					val = tsUndefined
					continue
				}
				return nil, fmt.Errorf("line %d: cannot read property %q of undefined/null", propTok.line, propTok.val)
			}
			if m, ok := val.(map[string]any); ok {
				if prop, exists := m[propTok.val]; exists {
					val = prop
				} else {
					val = tsUndefined
				}
			} else {
				val = tsUndefined
			}
		case tokLBrack:
			p.pos++
			idxVal, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expect(tokRBrack); err != nil {
				return nil, err
			}
			switch container := val.(type) {
			case map[string]any:
				if prop, ok := container[tsToString(idxVal)]; ok {
					val = prop
				} else {
					val = tsUndefined
				}
			case []any:
				if f, ok := idxVal.(float64); ok && int(f) >= 0 && int(f) < len(container) {
					val = container[int(f)]
				} else {
					val = tsUndefined
				}
			default:
				val = tsUndefined
			}
		case tokLParen:
			callLine := p.cur().line
			p.pos++
			var args []any
			for p.cur().kind != tokEOF && p.cur().kind != tokRParen {
				arg, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				args = append(args, arg)
				if !p.match(tokComma) {
					break
				}
			}
			if _, err := p.expect(tokRParen); err != nil {
				return nil, err
			}
			fn, ok := val.(tsFunc)
			if !ok {
				return nil, fmt.Errorf("line %d: value of type %T is not callable", callLine, val)
			}
			res, err := fn(args)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", callLine, err)
			}
			val = res
		default:
			return val, nil
		}
	}
}

func (p *tsParser) parsePrimary() (any, error) {
	t := p.cur()
	switch t.kind {
	case tokString:
		p.pos++
		return t.val, nil
	case tokTemplate:
		p.pos++
		return p.evalTemplate(t.val)
	case tokNumber:
		p.pos++
		clean := strings.ReplaceAll(t.val, "_", "")
		if strings.HasPrefix(clean, "0x") || strings.HasPrefix(clean, "0X") {
			n, err := strconv.ParseInt(clean[2:], 16, 64)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid hex number %q: %w", t.line, t.val, err)
			}
			return float64(n), nil
		}
		f, err := strconv.ParseFloat(clean, 64)
		if err != nil {
			return nil, fmt.Errorf("line %d: invalid number %q: %w", t.line, t.val, err)
		}
		return f, nil
	case tokIdent:
		p.pos++
		switch t.val {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		case "undefined":
			return tsUndefined, nil
		default:
			if v, ok := p.env[t.val]; ok {
				return v, nil
			}
			return tsUndefined, nil
		}
	case tokLParen:
		p.pos++
		v, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tokRParen); err != nil {
			return nil, err
		}
		return v, nil
	case tokLBrace:
		return p.parseObject()
	case tokLBrack:
		return p.parseArray()
	default:
		return nil, fmt.Errorf("line %d: unexpected token %q", t.line, t.val)
	}
}

func (p *tsParser) parseObject() (map[string]any, error) {
	p.pos++ // skip '{'
	obj := make(map[string]any)
	for p.cur().kind != tokEOF && p.cur().kind != tokRBrace {
		if p.match(tokSpread) {
			spreadVal, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if m, ok := spreadVal.(map[string]any); ok {
				for k, v := range m {
					obj[k] = v
				}
			}
			p.match(tokComma)
			continue
		}

		var key string
		switch p.cur().kind {
		case tokIdent, tokString, tokNumber:
			key = p.cur().val
			p.pos++
		case tokLBrack:
			p.pos++
			kv, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expect(tokRBrack); err != nil {
				return nil, err
			}
			key = tsToString(kv)
		default:
			return nil, fmt.Errorf("line %d: expected object key, got %q", p.cur().line, p.cur().val)
		}

		if p.match(tokColon) {
			val, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			obj[key] = val
		} else {
			// Shorthand property `{ foo }`.
			if v, ok := p.env[key]; ok {
				obj[key] = v
			} else {
				obj[key] = tsUndefined
			}
		}
		if !p.match(tokComma) {
			break
		}
	}
	if _, err := p.expect(tokRBrace); err != nil {
		return nil, err
	}
	return obj, nil
}

func (p *tsParser) parseArray() ([]any, error) {
	p.pos++ // skip '['
	var arr []any
	for p.cur().kind != tokEOF && p.cur().kind != tokRBrack {
		if p.match(tokSpread) {
			spreadVal, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if s, ok := spreadVal.([]any); ok {
				arr = append(arr, s...)
			}
			p.match(tokComma)
			continue
		}
		v, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		arr = append(arr, v)
		if !p.match(tokComma) {
			break
		}
	}
	if _, err := p.expect(tokRBrack); err != nil {
		return nil, err
	}
	return arr, nil
}

func (p *tsParser) evalTemplate(raw string) (string, error) {
	var sb strings.Builder
	for i := 0; i < len(raw); {
		if raw[i] == '\\' && i+1 < len(raw) {
			switch raw[i+1] {
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			case '`', '\\', '$':
				sb.WriteByte(raw[i+1])
			default:
				sb.WriteByte(raw[i+1])
			}
			i += 2
			continue
		}
		if raw[i] == '$' && i+1 < len(raw) && raw[i+1] == '{' {
			i += 2
			start := i
			depth := 1
			for i < len(raw) && depth > 0 {
				if raw[i] == '{' {
					depth++
				} else if raw[i] == '}' {
					depth--
				}
				if depth > 0 {
					i++
				}
			}
			exprSrc := raw[start:i]
			if i < len(raw) {
				i++ // skip '}'
			}
			toks, err := lexTS(exprSrc)
			if err != nil {
				return "", err
			}
			ep := &tsParser{toks: toks, env: p.env, opts: p.opts}
			v, err := ep.parseExpr()
			if err != nil {
				return "", err
			}
			sb.WriteString(tsToString(v))
			continue
		}
		sb.WriteByte(raw[i])
		i++
	}
	return sb.String(), nil
}

func isTruthy(v any) bool {
	switch x := v.(type) {
	case nil, tsUndefinedType:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	default:
		return true
	}
}

func tsEqual(a, b any) bool {
	if a == tsUndefined && b == tsUndefined {
		return true
	}
	if a == nil && b == nil {
		return true
	}
	switch x := a.(type) {
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	default:
		return false
	}
}

func tsToString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case tsUndefinedType:
		return "undefined"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

func tsTypeOf(v any) string {
	switch v.(type) {
	case tsUndefinedType:
		return "undefined"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case tsFunc:
		return "function"
	default:
		return "object"
	}
}
