package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/AbrahamCete/oepm-cli/internal/jsonx"
	"github.com/AbrahamCete/oepm-cli/internal/oepm"
	"github.com/AbrahamCete/oepm-cli/internal/safe"
)

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type toolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations toolAnnotations `json:"annotations"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func parseObjectNoDuplicateKeys(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		if _, exists := fields[key]; exists {
			return nil, errors.New("duplicate key")
		}
		if len(fields) >= maxMCPObjectKeys {
			return nil, errors.New("object key limit exceeded")
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("unterminated JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing tokens")
	}
	return fields, nil
}

func validateMetaObject(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("_meta must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	if v, ok := fields["progressToken"]; ok && !isValidProgressToken(v) {
		return errors.New("_meta.progressToken must be a string or integer")
	}
	return nil
}

func isValidProgressToken(raw json.RawMessage) bool {
	tv := trimJSONWhitespace(raw)
	if len(tv) == 0 {
		return false
	}
	if tv[0] == '"' {
		if jsonx.HasUnpairedSurrogateEscape(tv) {
			return false
		}
		var s string
		return json.Unmarshal(tv, &s) == nil
	}
	if (tv[0] >= '0' && tv[0] <= '9') || tv[0] == '-' {
		_, err := jsonx.ParseExactJSONInt64(tv)
		return err == nil
	}
	return false
}

func validateEmptyObjectParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		if k != "_meta" {
			return errors.New("unexpected parameter")
		}
		if err := validateMetaObject(v); err != nil {
			return err
		}
	}
	return nil
}

func validateToolsListParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		switch k {
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return err
			}
		case "cursor":
			s, err := decodeString(v, "cursor")
			if err != nil {
				return errors.New("cursor must be a string")
			}
			if s != "" {
				return errors.New("invalid cursor: tools/list does not support pagination")
			}
		default:
			return errors.New("unexpected parameter")
		}
	}
	return nil
}

func validateClientCapabilities(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("capabilities must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	if rawRoots, ok := fields["roots"]; ok {
		tr := trimJSONWhitespace(rawRoots)
		if len(tr) == 0 || tr[0] != '{' {
			return errors.New("capabilities.roots must be a JSON object")
		}
		rootsFields, err := parseObjectNoDuplicateKeys(tr)
		if err != nil {
			return fmt.Errorf("capabilities.roots: %w", err)
		}
		if rawLC, okLC := rootsFields["listChanged"]; okLC {
			tlc := trimJSONWhitespace(rawLC)
			if !bytes.Equal(tlc, []byte("true")) && !bytes.Equal(tlc, []byte("false")) {
				return errors.New("capabilities.roots.listChanged must be a boolean")
			}
		}
	}
	for _, key := range []string{"sampling", "elicitation", "experimental"} {
		if rawVal, ok := fields[key]; ok {
			tv := trimJSONWhitespace(rawVal)
			if len(tv) == 0 || tv[0] != '{' {
				return fmt.Errorf("capabilities.%s must be a JSON object", key)
			}
		}
	}
	return nil
}

func handleInitialize(id json.RawMessage, version string, rawParams json.RawMessage, hasParams bool) (rpcResponse, bool) {
	if !hasParams {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: params object is required"}}, false
	}
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: expected JSON object"}}, false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}
	if rawMeta, ok := fields["_meta"]; ok {
		if err := validateMetaObject(rawMeta); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
		}
	}
	rawProto, okProto := fields["protocolVersion"]
	if !okProto {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	protoReq, err := decodeString(rawProto, "protocolVersion")
	if err != nil || strings.TrimSpace(protoReq) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	rawCaps, okCaps := fields["capabilities"]
	if !okCaps {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities must be a JSON object"}}, false
	}
	if err := validateClientCapabilities(rawCaps); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}
	rawClient, okClient := fields["clientInfo"]
	trimmedClient := trimJSONWhitespace(rawClient)
	if !okClient || len(trimmedClient) == 0 || trimmedClient[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo must be a JSON object"}}, false
	}
	clientFields, err := parseObjectNoDuplicateKeys(trimmedClient)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	rn, okN := clientFields["name"]
	if !okN {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	clientName, err := decodeString(rn, "clientInfo.name")
	if err != nil || strings.TrimSpace(clientName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	rv, okV := clientFields["version"]
	if !okV {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.version must be a non-empty string"}}, false
	}
	clientVer, err := decodeString(rv, "clientInfo.version")
	if err != nil || strings.TrimSpace(clientVer) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.version must be a non-empty string"}}, false
	}
	proto := defaultProtocolVersion
	if supportedProtocolVersions[protoReq] {
		proto = protoReq
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"protocolVersion": proto,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "oepm-cli", "version": version},
		},
	}, true
}

func listTools() []toolDefinition {
	ro := toolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
		OpenWorldHint:   true,
	}
	tomoProp := map[string]any{"type": "integer", "minimum": 1, "maximum": 3, "description": "BOPI Tomo: 1 (trademarks), 2 (inventions/patents), or 3 (industrial designs)."}
	return []toolDefinition{
		{
			Name:        "oepm_bopi_latest",
			Description: "Fetch the latest BOPI bulletin metadata for a Tomo (1, 2, or 3) from OEPM /ultimasPublicaciones. Read-only metadata with OEPM reuse attribution.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"tomo"},
				"properties": map[string]any{
					"tomo": tomoProp,
				},
			},
			Annotations: ro,
		},
		{
			Name:        "oepm_bopi_by_date",
			Description: "Fetch BOPI publication metadata for a Tomo and calendar date (ISO YYYY-MM-DD; formatted to OEPM DD-MM-YYYY). Returns a not_found tool error when no bulletin was published that day.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"tomo", "fecha"},
				"properties": map[string]any{
					"tomo":  tomoProp,
					"fecha": map[string]any{"type": "string", "pattern": `^[0-9]{4}-[0-9]{2}-[0-9]{2}$`, "description": "ISO publication date YYYY-MM-DD (e.g. 2026-12-23)."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "oepm_bopi_search",
			Description: "Search OEPM BOPI annotations (trademarks Tomo 1, inventions/patents Tomo 2, designs Tomo 3) via read-only POST /buscarAnotaciones with the complete OEPM BusquedaAnotacionBody payload. Filters limited to one Tomo are rejected elsewhere because OEPM would ignore them; OEPM has no title filter for Tomo 2 or 3. Returns honest totals (omitted when absent or inconsistent).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"tomo"},
				"properties": map[string]any{
					"tomo":             tomoProp,
					"text":             map[string]any{"type": "string", "minLength": 1, "maxLength": oepm.MaxTextLength, "description": "Optional free-text search term (textoBusqueda)."},
					"denominacion":     map[string]any{"type": "string", "minLength": 1, "maxLength": oepm.MaxTextLength, "description": "Optional trademark name filter, matched as contains (denominacionTexto). Tomo 1 only."},
					"titular":          map[string]any{"type": "string", "minLength": 1, "maxLength": oepm.MaxFieldLength, "description": "Optional applicant/titleholder filter (solicitanteTitular)."},
					"inventor":         map[string]any{"type": "string", "minLength": 1, "maxLength": oepm.MaxFieldLength, "description": "Optional inventor filter (inventor). Tomo 2 only."},
					"numero_solicitud": map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "description": "Optional application number filter (numeroSolicitud)."},
					"modalidad":        map[string]any{"type": "string", "minLength": 1, "maxLength": 16, "description": "Optional modality identifier (selectedModalidadId)."},
					"capitulo":         map[string]any{"type": "string", "minLength": 1, "maxLength": 16, "description": "Optional chapter identifier (selectedCapituloId)."},
					"subcapitulo":      map[string]any{"type": "string", "minLength": 1, "maxLength": 16, "description": "Optional subchapter identifier (selectedsubCapituloId). Requires capitulo."},
					"niza":             map[string]any{"type": "string", "minLength": 1, "maxLength": 16, "description": "Optional Nice classification (clasificacionNiza). Tomo 1 only."},
					"cip":              map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "description": "Optional IPC/CIP classification (clasificacionCIP). Tomo 2 only."},
					"locarno":          map[string]any{"type": "string", "minLength": 1, "maxLength": 32, "description": "Optional Locarno classification (clasificacionLocarno). Tomo 3 only."},
					"ley":              map[string]any{"type": "string", "minLength": 1, "maxLength": 16, "description": "Optional law identifier from oepm_bopi_catalog (selectedLeyId). Tomo 3 only."},
					"fecha_desde":      map[string]any{"type": "string", "pattern": `^[0-9]{4}-[0-9]{2}-[0-9]{2}$`, "description": "Optional earliest publication date, ISO YYYY-MM-DD."},
					"fecha_hasta":      map[string]any{"type": "string", "pattern": `^[0-9]{4}-[0-9]{2}-[0-9]{2}$`, "description": "Optional latest publication date, ISO YYYY-MM-DD. Requires fecha_desde."},
					"viena": map[string]any{
						"description": "Optional Vienna classification codes in compact digits, such as 260101 (at most 10). Tomo 1 only.",
						"oneOf": []any{
							map[string]any{"type": "string", "minLength": 1, "maxLength": 320, "description": "Comma-separated Vienna codes."},
							map[string]any{"type": "array", "maxItems": oepm.MaxVienaItems, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 32}},
						},
					},
					"inicio": map[string]any{"type": "integer", "minimum": oepm.MinInicio, "maximum": oepm.MaxInicio, "description": "Row offset, starting at 0 (default 0). For the next page, add fin."},
					"fin":    map[string]any{"type": "integer", "minimum": oepm.MinFin, "maximum": oepm.MaxFin, "description": "Page size, not an end index (default 20, max 200)."},
					"orden":  map[string]any{"type": "integer", "minimum": 0, "maximum": 1, "description": "Sort by publication date: 0 = newest first, 1 = oldest first (default 0)."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "oepm_bopi_catalog",
			Description: "List BOPI chapters, laws (Tomo 3 via leyesTomo3), and modalities for a Tomo. Read-only catalog metadata with OEPM attribution.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"tomo"},
				"properties": map[string]any{
					"tomo": tomoProp,
				},
			},
			Annotations: ro,
		},
		{
			Name:        "oepm_bopi_cve",
			Description: "Verify an OEPM BOPI CVE identifier (CVE-BOPI-T<1|2|3>-<YYYYMMDD>-<8 digits>) via buscarPublicacionesCve and paginascsv/cargar. Returns a not_found tool error for unknown CVEs. Metadata and page references only; never downloads PDFs.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"cve"},
				"properties": map[string]any{
					"cve": map[string]any{"type": "string", "pattern": `^CVE-BOPI-T[1-3]-[0-9]{8}-[0-9]{8}$`, "description": "BOPI CVE identifier (e.g. CVE-BOPI-T1-20120402-00020345)."},
				},
			},
			Annotations: ro,
		},
	}
}

func parseStrictArgs(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("arguments must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return nil, err
	}
	for k, v := range fields {
		if !allowed[k] {
			return nil, errors.New("unknown argument")
		}
		if bytes.Equal(trimJSONWhitespace(v), []byte("null")) {
			return nil, fmt.Errorf("argument %q must not be null", k)
		}
	}
	return fields, nil
}

func decodeString(raw json.RawMessage, name string) (string, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	if jsonx.HasUnpairedSurrogateEscape(trimmed) {
		return "", fmt.Errorf("argument %q contains an unpaired UTF-16 surrogate escape", name)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	return s, nil
}

func decodeIntegral(raw json.RawMessage, name string, minVal, maxVal int) (int, error) {
	trimmed := trimJSONWhitespace(raw)
	n, err := jsonx.ParseExactJSONInt64(trimmed)
	if err != nil {
		return 0, fmt.Errorf("argument %q must be an integer", name)
	}
	if n < int64(minVal) || n > int64(maxVal) {
		return 0, fmt.Errorf("argument %q must be an integer between %d and %d", name, minVal, maxVal)
	}
	return int(n), nil
}

func decodeViena(raw json.RawMessage) ([]string, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '"' {
		s, err := decodeString(trimmed, "viena")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(s) == "" {
			return nil, errors.New(`argument "viena" must not be empty`)
		}
		parts := strings.Split(s, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				return nil, errors.New(`argument "viena" contains an empty classification`)
			}
			out = append(out, p)
		}
		return out, nil
	}
	if trimmed[0] != '[' {
		return nil, errors.New(`argument "viena" must be a string or array of strings`)
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(trimmed, &rawItems); err != nil {
		return nil, errors.New(`argument "viena" must be a string or array of strings`)
	}
	if len(rawItems) > oepm.MaxVienaItems {
		return nil, fmt.Errorf(`argument "viena" accepts at most %d items`, oepm.MaxVienaItems)
	}
	out := make([]string, 0, len(rawItems))
	for _, it := range rawItems {
		s, err := decodeString(it, "viena item")
		if err != nil {
			return nil, errors.New(`argument "viena" must contain only strings`)
		}
		out = append(out, s)
	}
	return out, nil
}

func invalidParamsError(id json.RawMessage, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: boundErrorMessage("invalid arguments: " + msg)}}
}

type boundedRawBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedRawBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		return 0, errFrameTooLarge
	}
	return b.buf.Write(p)
}

// toolJSONResponse encodes tool results as compact JSON inside content[0].text with bounded
// intermediate buffering so oversized payloads abort immediately at maxResponseBytes.
func toolJSONResponse(id json.RawMessage, payload any, isError bool, maxBytes int) rpcResponse {
	if maxBytes <= 0 {
		maxBytes = maxResponseFrameBytes
	}
	bb := &boundedRawBuffer{limit: maxBytes}
	enc := json.NewEncoder(bb)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		if errors.Is(err, errFrameTooLarge) {
			return toolJSONResponse(id, map[string]any{
				"error": map[string]any{
					"code":    "response_too_large",
					"message": fmt.Sprintf("response exceeded %d-byte output limit; retry with a narrower filter or smaller range", maxBytes),
				},
			}, true, maxBytes)
		}
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "failed to encode tool response"}}
	}
	text := strings.TrimSuffix(bb.buf.String(), "\n")
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: toolCallResult{
			Content: []toolContent{{Type: "text", Text: text}},
			IsError: isError,
		},
	}
}

func mapDomainError(id json.RawMessage, err error, maxBytes int) rpcResponse {
	var valErr *oepm.ValidationError
	if errors.As(err, &valErr) {
		return invalidParamsError(id, valErr.Message)
	}
	var nfErr *oepm.NotFoundError
	if errors.As(err, &nfErr) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "not_found",
				"message": safe.BoundRedacted(nfErr.Message, 512),
			},
		}, true, maxBytes)
	}
	var upErr *oepm.UpstreamError
	if errors.As(err, &upErr) {
		code := "upstream_error"
		if upErr.Blocked {
			code = "rate_limited"
		}
		errObj := map[string]any{
			"code":    code,
			"message": safe.BoundRedacted(upErr.Message, 512),
		}
		if upErr.StatusCode > 0 {
			errObj["status_code"] = upErr.StatusCode
		}
		if upErr.RetryAfter != "" {
			errObj["retry_after"] = safe.BoundRedacted(upErr.RetryAfter, 64)
		}
		return toolJSONResponse(id, map[string]any{"error": errObj}, true, maxBytes)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "timeout",
				"message": "request timed out",
			},
		}, true, maxBytes)
	}
	return toolJSONResponse(id, map[string]any{
		"error": map[string]any{
			"code":    "internal_error",
			"message": safe.BoundRedacted(err.Error(), 512),
		},
	}, true, maxBytes)
}

func handleToolCall(ctx context.Context, client *oepm.Client, id json.RawMessage, rawParams json.RawMessage, maxBytes int) rpcResponse {
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: expected JSON object"}}
	}
	topFields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
	}
	var (
		name    string
		rawArgs json.RawMessage
		hasName bool
		hasArgs bool
	)
	for k, v := range topFields {
		switch k {
		case "name":
			s, err := decodeString(v, "name")
			if err != nil || strings.TrimSpace(s) == "" || !utf8.ValidString(s) {
				return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name must be a non-empty string"}}
			}
			name, hasName = s, true
		case "arguments":
			rawArgs, hasArgs = v, true
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
			}
		default:
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: unexpected parameter"}}
		}
	}
	if !hasName {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name is required"}}
	}
	if !hasArgs {
		rawArgs = json.RawMessage(`{}`)
	}
	if trimmedArgs := trimJSONWhitespace(rawArgs); len(trimmedArgs) == 0 || trimmedArgs[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: arguments must be a JSON object"}}
	}
	switch name {
	case "oepm_bopi_latest":
		return callLatest(ctx, client, id, rawArgs, maxBytes)
	case "oepm_bopi_by_date":
		return callByDate(ctx, client, id, rawArgs, maxBytes)
	case "oepm_bopi_search":
		return callSearch(ctx, client, id, rawArgs, maxBytes)
	case "oepm_bopi_catalog":
		return callCatalog(ctx, client, id, rawArgs, maxBytes)
	case "oepm_bopi_cve":
		return callCVE(ctx, client, id, rawArgs, maxBytes)
	default:
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: unknown tool"}}
	}
}

func callLatest(ctx context.Context, client *oepm.Client, id json.RawMessage, rawArgs json.RawMessage, maxBytes int) rpcResponse {
	args, err := parseStrictArgs(rawArgs, map[string]bool{"tomo": true})
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	rawTomo, ok := args["tomo"]
	if !ok {
		return invalidParamsError(id, `missing required argument "tomo"`)
	}
	tomo, err := decodeIntegral(rawTomo, "tomo", 1, 3)
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	res, err := client.Latest(ctx, tomo)
	if err != nil {
		return mapDomainError(id, err, maxBytes)
	}
	return toolJSONResponse(id, res, false, maxBytes)
}

func callByDate(ctx context.Context, client *oepm.Client, id json.RawMessage, rawArgs json.RawMessage, maxBytes int) rpcResponse {
	args, err := parseStrictArgs(rawArgs, map[string]bool{"tomo": true, "fecha": true})
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	rawTomo, ok := args["tomo"]
	if !ok {
		return invalidParamsError(id, `missing required argument "tomo"`)
	}
	tomo, err := decodeIntegral(rawTomo, "tomo", 1, 3)
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	rawFecha, ok := args["fecha"]
	if !ok {
		return invalidParamsError(id, `missing required argument "fecha"`)
	}
	fecha, err := decodeString(rawFecha, "fecha")
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	if _, err := oepm.ValidateISODate(fecha); err != nil {
		return invalidParamsError(id, err.Error())
	}
	res, err := client.ByDate(ctx, tomo, fecha)
	if err != nil {
		return mapDomainError(id, err, maxBytes)
	}
	return toolJSONResponse(id, res, false, maxBytes)
}

func callSearch(ctx context.Context, client *oepm.Client, id json.RawMessage, rawArgs json.RawMessage, maxBytes int) rpcResponse {
	allowed := map[string]bool{
		"tomo": true, "text": true, "denominacion": true, "titular": true, "inventor": true,
		"numero_solicitud": true, "modalidad": true, "capitulo": true, "subcapitulo": true,
		"niza": true, "cip": true, "viena": true, "locarno": true, "ley": true,
		"fecha_desde": true, "fecha_hasta": true, "inicio": true, "fin": true, "orden": true,
	}
	args, err := parseStrictArgs(rawArgs, allowed)
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	rawTomo, ok := args["tomo"]
	if !ok {
		return invalidParamsError(id, `missing required argument "tomo"`)
	}
	tomo, err := decodeIntegral(rawTomo, "tomo", 1, 3)
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	f := oepm.SearchFilters{Tomo: tomo, Fin: oepm.DefaultFin}
	for _, arg := range []struct {
		name string
		dst  *string
	}{
		{"text", &f.Texto},
		{"denominacion", &f.Denominacion},
		{"titular", &f.Titular},
		{"inventor", &f.Inventor},
		{"numero_solicitud", &f.NumeroSolicitud},
		{"modalidad", &f.Modalidad},
		{"capitulo", &f.Capitulo},
		{"subcapitulo", &f.Subcapitulo},
		{"niza", &f.Niza},
		{"cip", &f.CIP},
		{"locarno", &f.Locarno},
		{"ley", &f.Ley},
		{"fecha_desde", &f.FechaDesde},
		{"fecha_hasta", &f.FechaHasta},
	} {
		v, ok := args[arg.name]
		if !ok {
			continue
		}
		s, err := decodeString(v, arg.name)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		if s == "" {
			return invalidParamsError(id, fmt.Sprintf("argument %q must not be empty", arg.name))
		}
		*arg.dst = s
	}
	if v, ok := args["viena"]; ok {
		vals, err := decodeViena(v)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		f.Viena = vals
	}
	if v, ok := args["inicio"]; ok {
		n, err := decodeIntegral(v, "inicio", oepm.MinInicio, oepm.MaxInicio)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		f.Inicio = n
	}
	if v, ok := args["fin"]; ok {
		n, err := decodeIntegral(v, "fin", oepm.MinFin, oepm.MaxFin)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		f.Fin = n
	}
	if v, ok := args["orden"]; ok {
		n, err := decodeIntegral(v, "orden", 0, 1)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		f.Orden = n
	}
	if err := oepm.ValidateSearchFilters(f); err != nil {
		return invalidParamsError(id, err.Error())
	}
	res, err := client.Search(ctx, f)
	if err != nil {
		return mapDomainError(id, err, maxBytes)
	}
	return toolJSONResponse(id, res, false, maxBytes)
}

func callCatalog(ctx context.Context, client *oepm.Client, id json.RawMessage, rawArgs json.RawMessage, maxBytes int) rpcResponse {
	args, err := parseStrictArgs(rawArgs, map[string]bool{"tomo": true})
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	rawTomo, ok := args["tomo"]
	if !ok {
		return invalidParamsError(id, `missing required argument "tomo"`)
	}
	tomo, err := decodeIntegral(rawTomo, "tomo", 1, 3)
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	res, err := client.Catalog(ctx, tomo)
	if err != nil {
		return mapDomainError(id, err, maxBytes)
	}
	return toolJSONResponse(id, res, false, maxBytes)
}

func callCVE(ctx context.Context, client *oepm.Client, id json.RawMessage, rawArgs json.RawMessage, maxBytes int) rpcResponse {
	args, err := parseStrictArgs(rawArgs, map[string]bool{"cve": true})
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	rawCVE, ok := args["cve"]
	if !ok {
		return invalidParamsError(id, `missing required argument "cve"`)
	}
	cve, err := decodeString(rawCVE, "cve")
	if err != nil {
		return invalidParamsError(id, err.Error())
	}
	if err := oepm.ValidateCVE(cve); err != nil {
		return invalidParamsError(id, err.Error())
	}
	res, err := client.CVE(ctx, cve)
	if err != nil {
		return mapDomainError(id, err, maxBytes)
	}
	return toolJSONResponse(id, res, false, maxBytes)
}

func parseCancelledNotificationParams(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return "", false
	}
	var reqIDRaw json.RawMessage
	var hasReqID bool
	for k, v := range fields {
		switch k {
		case "requestId":
			reqIDRaw = v
			hasReqID = true
		case "reason":
			if _, err := decodeString(v, "reason"); err != nil {
				return "", false
			}
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return "", false
			}
		default:
			return "", false
		}
	}
	if !hasReqID {
		return "", false
	}
	return canonicalRequestID(reqIDRaw)
}
