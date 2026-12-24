package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/AbrahamCete/oepm-cli/internal/jsonx"
)

type mcpEnvelope struct {
	hasJSONRPC bool
	jsonrpc    json.RawMessage
	hasMethod  bool
	method     json.RawMessage
	hasID      bool
	id         json.RawMessage
	hasParams  bool
	params     json.RawMessage
}

var reservedEnvelopeKeys = map[string]string{
	"jsonrpc": "jsonrpc",
	"method":  "method",
	"id":      "id",
	"params":  "params",
	"result":  "result",
	"error":   "error",
}

// validateAndExtractMCPFrame performs single-pass whole-frame JSON validation before any
// allocation: root-inclusive depth <= 64, duplicate keys (exact and case-variant), unpaired
// UTF-16 surrogate escapes, reserved response keys and case variants, hybrid request/response
// envelopes, token/member/key-byte/number-byte caps, and cancellation checks.
func validateAndExtractMCPFrame(ctx context.Context, raw []byte) (mcpEnvelope, int, error) {
	if len(raw) == 0 {
		return mcpEnvelope{}, -32700, errors.New("parse error: empty JSON frame")
	}
	if raw[0] != '{' {
		if !json.Valid(raw) {
			return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
		}
		return mcpEnvelope{}, -32600, errors.New("invalid request: expected JSON object")
	}

	type frame struct {
		kind     byte
		state    byte // 0 start, 1 colon, 2 value, 3 comma/close
		seenKeys map[string]struct{}
		seenFold map[string]struct{}
		topKey   string
		valStart int
		capture  bool
	}

	var env mcpEnvelope
	var stack []frame
	i, n := 0, len(raw)
	totalMembers, totalTokens, totalKeyBytes := 0, 0, 0
	sawRoot := false

	skipWS := func() {
		for i < n && isJSONWhitespace(raw[i]) {
			i++
		}
	}
	bumpToken := func() error {
		totalTokens++
		if totalTokens > maxMCPTotalTokens {
			return errors.New("invalid request: JSON token safety limit exceeded")
		}
		if ctx != nil && totalTokens&0xff == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		return nil
	}
	bumpMember := func() error {
		totalMembers++
		if totalMembers > maxMCPTotalMembers {
			return errors.New("invalid request: JSON member/element safety limit exceeded")
		}
		return nil
	}
	finishValue := func(endPos int) {
		if len(stack) == 0 {
			sawRoot = true
			return
		}
		top := &stack[len(stack)-1]
		if len(stack) == 1 && top.kind == '{' && top.capture {
			slice := raw[top.valStart:endPos]
			switch top.topKey {
			case "jsonrpc":
				env.hasJSONRPC = true
				env.jsonrpc = slice
			case "method":
				env.hasMethod = true
				env.method = slice
			case "id":
				env.hasID = true
				env.id = slice
			case "params":
				env.hasParams = true
				env.params = slice
			}
			top.capture = false
			top.topKey = ""
		}
		top.state = 3
	}

	for {
		skipWS()
		if len(stack) == 0 {
			if sawRoot {
				if i < n {
					return mcpEnvelope{}, -32700, errors.New("parse error: trailing tokens")
				}
				return env, 0, nil
			}
			if i >= n {
				return mcpEnvelope{}, -32700, errors.New("parse error: truncated JSON")
			}
		} else {
			if i >= n {
				return mcpEnvelope{}, -32700, errors.New("parse error: truncated JSON")
			}
			top := &stack[len(stack)-1]
			if top.kind == '{' {
				switch top.state {
				case 0:
					if raw[i] == '}' {
						if err := bumpToken(); err != nil {
							return mcpEnvelope{}, -32600, err
						}
						i++
						stack = stack[:len(stack)-1]
						finishValue(i)
						continue
					}
					if raw[i] != '"' {
						return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
					}
					if err := bumpToken(); err != nil {
						return mcpEnvelope{}, -32600, err
					}
					end, hasEsc, code, err := scanMCPJSONString(raw, i)
					if err != nil {
						return mcpEnvelope{}, code, err
					}
					rawKeyLen := end - i - 2
					if rawKeyLen > maxMCPKeyBytes {
						return mcpEnvelope{}, -32600, errors.New("invalid request: object key exceeds length limit")
					}
					totalKeyBytes += rawKeyLen
					if totalKeyBytes > maxMCPAggregateKeyBytes {
						return mcpEnvelope{}, -32600, errors.New("invalid request: aggregate key bytes exceeded")
					}
					var key string
					if !hasEsc {
						key = string(raw[i+1 : end-1])
					} else if err := json.Unmarshal(raw[i:end], &key); err != nil {
						return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
					}
					if _, dup := top.seenKeys[key]; dup {
						return mcpEnvelope{}, -32600, errors.New("invalid request: duplicate key")
					}
					lowerKey := strings.ToLower(key)
					if _, dup := top.seenFold[lowerKey]; dup {
						return mcpEnvelope{}, -32600, errors.New("invalid request: case-variant duplicate key")
					}
					if len(top.seenKeys) >= maxMCPObjectKeys {
						return mcpEnvelope{}, -32600, errors.New("invalid request: object key limit exceeded")
					}
					if err := bumpMember(); err != nil {
						return mcpEnvelope{}, -32600, err
					}
					top.seenKeys[key] = struct{}{}
					top.seenFold[lowerKey] = struct{}{}
					if len(stack) == 1 {
						if !isExactTopLevelKey(key) {
							return mcpEnvelope{}, -32600, errors.New("invalid request: reserved or case-variant top-level key is not allowed")
						}
						if key == "result" || key == "error" {
							return mcpEnvelope{}, -32600, errors.New(`invalid request: reserved response field is not allowed in request frame`)
						}
						if key == "jsonrpc" || key == "method" || key == "id" || key == "params" {
							top.topKey = key
							top.capture = true
						}
					}
					top.state = 1
					i = end
					continue
				case 1:
					if raw[i] != ':' {
						return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
					}
					i++
					top.state = 2
					continue
				case 3:
					if raw[i] == '}' {
						if err := bumpToken(); err != nil {
							return mcpEnvelope{}, -32600, err
						}
						i++
						stack = stack[:len(stack)-1]
						finishValue(i)
						continue
					}
					if raw[i] != ',' {
						return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
					}
					i++
					skipWS()
					if i >= n || raw[i] != '"' {
						return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
					}
					top.state = 0
					continue
				}
				_ = top
			} else {
				switch top.state {
				case 0:
					if raw[i] == ']' {
						if err := bumpToken(); err != nil {
							return mcpEnvelope{}, -32600, err
						}
						i++
						stack = stack[:len(stack)-1]
						finishValue(i)
						continue
					}
					if err := bumpMember(); err != nil {
						return mcpEnvelope{}, -32600, err
					}
				case 3:
					if raw[i] == ']' {
						if err := bumpToken(); err != nil {
							return mcpEnvelope{}, -32600, err
						}
						i++
						stack = stack[:len(stack)-1]
						finishValue(i)
						continue
					}
					if raw[i] != ',' {
						return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
					}
					i++
					skipWS()
					if i >= n || raw[i] == ']' {
						return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
					}
					if err := bumpMember(); err != nil {
						return mcpEnvelope{}, -32600, err
					}
				}
			}
		}

		if len(stack) == 1 && stack[0].kind == '{' && stack[0].capture {
			stack[0].valStart = i
		}
		if err := bumpToken(); err != nil {
			return mcpEnvelope{}, -32600, err
		}
		switch raw[i] {
		case '{':
			if len(stack) >= maxJSONValidationDepth {
				return mcpEnvelope{}, -32600, errors.New("invalid request: JSON nesting depth exceeded")
			}
			stack = append(stack, frame{
				kind:     '{',
				state:    0,
				seenKeys: make(map[string]struct{}),
				seenFold: make(map[string]struct{}),
			})
			i++
		case '[':
			if len(stack) >= maxJSONValidationDepth {
				return mcpEnvelope{}, -32600, errors.New("invalid request: JSON nesting depth exceeded")
			}
			stack = append(stack, frame{kind: '[', state: 0})
			i++
		case '"':
			end, _, code, err := scanMCPJSONString(raw, i)
			if err != nil {
				return mcpEnvelope{}, code, err
			}
			i = end
			finishValue(i)
		case 't':
			if i+4 > n || string(raw[i:i+4]) != "true" {
				return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
			}
			i += 4
			finishValue(i)
		case 'f':
			if i+5 > n || string(raw[i:i+5]) != "false" {
				return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
			}
			i += 5
			finishValue(i)
		case 'n':
			if i+4 > n || string(raw[i:i+4]) != "null" {
				return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
			}
			i += 4
			finishValue(i)
		default:
			if raw[i] == '-' || (raw[i] >= '0' && raw[i] <= '9') {
				end, err := scanMCPJSONNumber(raw, i)
				if err != nil {
					return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
				}
				if end-i > maxMCPNumberBytes {
					return mcpEnvelope{}, -32600, errors.New("invalid request: number token exceeds length limit")
				}
				i = end
				finishValue(i)
			} else {
				return mcpEnvelope{}, -32700, errors.New("parse error: malformed JSON")
			}
		}
	}
}

func isExactTopLevelKey(key string) bool {
	if _, ok := reservedEnvelopeKeys[key]; ok {
		return true
	}
	lower := strings.ToLower(key)
	if _, isReserved := reservedEnvelopeKeys[lower]; isReserved {
		return false
	}
	// Extension fields are allowed as long as their case-fold does not collide with reserved keys.
	return true
}

func scanMCPJSONString(raw []byte, start int) (end int, hasEsc bool, errCode int, err error) {
	n := len(raw)
	if start >= n || raw[start] != '"' {
		return 0, false, -32700, errors.New("parse error: malformed JSON")
	}
	for i := start + 1; i < n; i++ {
		c := raw[i]
		if c == '"' {
			return i + 1, hasEsc, 0, nil
		}
		if c < 0x20 {
			return 0, false, -32700, errors.New("parse error: malformed JSON")
		}
		if c != '\\' {
			continue
		}
		hasEsc = true
		i++
		if i >= n {
			return 0, false, -32700, errors.New("parse error: malformed JSON")
		}
		switch raw[i] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		case 'u':
			if i+5 > n {
				return 0, false, -32700, errors.New("parse error: malformed JSON")
			}
			u1, ok := parseMCPHex4(raw[i+1 : i+5])
			if !ok {
				return 0, false, -32700, errors.New("parse error: malformed JSON")
			}
			if u1 >= 0xD800 && u1 <= 0xDBFF {
				if i+11 > n || raw[i+5] != '\\' || raw[i+6] != 'u' {
					return 0, false, -32600, errors.New("invalid request: unpaired UTF-16 surrogate escape")
				}
				u2, ok2 := parseMCPHex4(raw[i+7 : i+11])
				if !ok2 || u2 < 0xDC00 || u2 > 0xDFFF {
					return 0, false, -32600, errors.New("invalid request: unpaired UTF-16 surrogate escape")
				}
				i += 10
			} else if u1 >= 0xDC00 && u1 <= 0xDFFF {
				return 0, false, -32600, errors.New("invalid request: unpaired UTF-16 surrogate escape")
			} else {
				i += 4
			}
		default:
			return 0, false, -32700, errors.New("parse error: malformed JSON")
		}
	}
	return 0, false, -32700, errors.New("parse error: malformed JSON")
}

func parseMCPHex4(b []byte) (uint16, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v uint16
	for i := 0; i < 4; i++ {
		c := b[i]
		var d uint16
		switch {
		case c >= '0' && c <= '9':
			d = uint16(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint16(c-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | d
	}
	return v, true
}

func scanMCPJSONNumber(raw []byte, start int) (int, error) {
	n := len(raw)
	i := start
	if i < n && raw[i] == '-' {
		i++
	}
	if i >= n {
		return 0, errors.New("malformed JSON number")
	}
	if raw[i] == '0' {
		i++
	} else if raw[i] >= '1' && raw[i] <= '9' {
		i++
		for i < n && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
	} else {
		return 0, errors.New("malformed JSON number")
	}
	if i < n && raw[i] == '.' {
		i++
		if i >= n || raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("malformed JSON number")
		}
		for i < n && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
	}
	if i < n && (raw[i] == 'e' || raw[i] == 'E') {
		i++
		if i < n && (raw[i] == '+' || raw[i] == '-') {
			i++
		}
		if i >= n || raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("malformed JSON number")
		}
		for i < n && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
	}
	return i, nil
}

func trimJSONWhitespace(b []byte) []byte { return jsonx.TrimWS(b) }

func isJSONWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func canonicalRequestID(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || len(trimmed) > maxRequestIDBytes || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		if jsonx.HasUnpairedSurrogateEscape(trimmed) {
			return "", false
		}
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", false
		}
		return "s:" + s, true
	}
	if (trimmed[0] >= '0' && trimmed[0] <= '9') || trimmed[0] == '-' {
		n, err := jsonx.ParseExactJSONInt64(trimmed)
		if err != nil {
			return "", false
		}
		return "n:" + jsonInt(n), true
	}
	return "", false
}

func jsonInt(n int64) string {
	// Avoid importing strconv in this file's public surface; simple decimal formatting.
	if n == 0 {
		return "0"
	}
	neg := n < 0
	var buf [24]byte
	i := len(buf)
	var u uint64
	if neg {
		u = uint64(-(n + 1)) + 1
	} else {
		u = uint64(n)
	}
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
