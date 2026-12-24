package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AbrahamCete/oepm-cli/internal/oepm"
)

func handshakeLines() []string {
	return []string{
		fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":%s}`, initParamsJSON("2025-06-18")),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	}
}

func callLine(id int, name, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, name, args)
}

func TestSearchArgumentsRejectedBeforeIO(t *testing.T) {
	bad := []string{
		`{"tomo":2,"denominacion":"bicicleta"}`,
		`{"tomo":3,"denominacion":"silla"}`,
		`{"tomo":1,"text":"x","inventor":"y"}`,
		`{"tomo":1,"text":"x","cip":"B62K"}`,
		`{"tomo":2,"text":"x","niza":"25"}`,
		`{"tomo":3,"text":"x","viena":["260101"]}`,
		`{"tomo":1,"text":"x","subcapitulo":"36"}`,
		`{"tomo":1,"text":"x","fecha_hasta":"2026-12-23"}`,
		`{"tomo":1,"text":"x","locarno":"06"}`,
		`{"tomo":1,"text":"x","fin":0}`,
		`{"tomo":1,"text":"x","titular":""}`,
	}
	m := newMockOEPM(t)
	lines := handshakeLines()
	for i, args := range bad {
		lines = append(lines, callLine(100+i, "oepm_bopi_search", args))
	}
	resps, err := runMCP(t, m, defaultServeOptions(), lines...)
	if err != nil {
		t.Fatalf("serveStdio: %v", err)
	}
	for i, args := range bad {
		r := byID(resps, fmt.Sprint(100+i))
		if r == nil || r.Error == nil || r.Error.Code != -32602 || strings.Contains(r.Error.Message, "unknown argument") {
			t.Errorf("%s: %+v", args, r)
		}
	}
	if m.hits.Load() != 0 {
		t.Fatalf("rejected arguments performed %d requests", m.hits.Load())
	}
}

func TestSearchNewFiltersAndPaging(t *testing.T) {
	m := newMockOEPM(t)
	m.searchOut = `[]`
	lines := append(handshakeLines(), callLine(5, "oepm_bopi_search",
		`{"tomo":3,"fecha_desde":"2026-12-01","fecha_hasta":"2026-12-23","locarno":"06","ley":"4","inicio":400,"fin":20}`))
	resps, err := runMCP(t, m, defaultServeOptions(), lines...)
	if err != nil {
		t.Fatalf("serveStdio: %v", err)
	}
	if r := byID(resps, "5"); r == nil || r.Error != nil {
		t.Fatalf("search response: %+v", r)
	}
	for k, want := range map[string]string{
		"fechaPublicacionDesde": `"2026-12-01"`, "fechaPublicacionHasta": `"2026-12-23"`,
		"clasificacionLocarno": `"06"`, "selectedLeyId": `"4"`,
	} {
		if got := string(m.lastSearch[k]); got != want {
			t.Errorf("%s = %s, want %s", k, got, want)
		}
	}
}

func TestLookupMissesAreToolErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/buscarPublicacionesCve/") {
			_, _ = io.WriteString(w, `{"id_PAGINA_CSV":""}`)
		}
	}))
	defer srv.Close()
	client := oepm.NewClient(oepm.WithBaseURL(srv.URL), oepm.WithRetryDelay(0))
	calls := []struct{ tool, args string }{
		{"oepm_bopi_cve", `{"cve":"CVE-BOPI-T1-20990101-00000001"}`},
		{"oepm_bopi_by_date", `{"tomo":1,"fecha":"2026-12-20"}`},
	}
	for _, c := range calls {
		params := fmt.Sprintf(`{"name":%q,"arguments":%s}`, c.tool, c.args)
		resp := handleToolCall(context.Background(), client, json.RawMessage(`1`), json.RawMessage(params), 0)
		res, ok := resp.Result.(toolCallResult)
		if !ok || !res.IsError || !strings.Contains(res.Content[0].Text, `"not_found"`) {
			t.Errorf("%s: %+v", c.tool, resp)
		}
	}
}

func TestSearchSchemaDocumentsLiveSemantics(t *testing.T) {
	raw, _ := json.Marshal(listTools())
	schema := string(raw)
	for _, want := range []string{"0 = newest first", "1 = oldest first", "Page size", "offset"} {
		if !strings.Contains(schema, want) {
			t.Errorf("tool schema missing %q", want)
		}
	}
	if strings.Contains(schema, "found=false") {
		t.Error("by_date still documents found=false")
	}
}

// slowReader drains steadily, but takes longer than one progress window per frame.
type slowReader struct {
	delay time.Duration
	limit int
	total int
}

func (w *slowReader) Write(p []byte) (int, error) {
	for off := 0; off < len(p); off += w.limit {
		time.Sleep(w.delay)
	}
	w.total += len(p)
	return len(p), nil
}

func TestSteadySlowReaderIsNotCutOff(t *testing.T) {
	m := newMockOEPM(t)
	m.searchOut = `[{"id":"1","xml_ANOTACION":"` + strings.Repeat("A", 1<<20) + `"}]`
	opts := defaultServeOptions()
	opts.writeProgressTimeout = 250 * time.Millisecond
	out := &slowReader{delay: 20 * time.Millisecond, limit: 32 << 10}
	in := strings.Join(append(handshakeLines(), callLine(2, "oepm_bopi_search", `{"tomo":1,"text":"marca"}`)), "\n") + "\n"
	if err := serveStdio(context.Background(), m.client(), "0.1.0", strings.NewReader(in), out, opts); err != nil {
		t.Fatalf("steady reader cut off after %d bytes: %v", out.total, err)
	}
	if out.total < 1<<20 {
		t.Fatalf("wrote %d bytes, want the full frame", out.total)
	}
}

func TestEOFDrainCoversToolTimeout(t *testing.T) {
	opts := defaultServeOptions()
	if opts.eofDrainTimeout <= opts.toolTimeout {
		t.Fatalf("EOF drain %v does not cover tool timeout %v", opts.eofDrainTimeout, opts.toolTimeout)
	}
	if opts.toolTimeout < 60*time.Second {
		t.Fatalf("tool timeout %v is below observed live latency", opts.toolTimeout)
	}
}
