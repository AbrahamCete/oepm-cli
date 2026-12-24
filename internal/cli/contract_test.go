package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestNotFoundExitCodesWithLivePayloads(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		handler http.HandlerFunc
	}{
		{"unknown cve", []string{"cve", "CVE-BOPI-T1-20990101-00000001"}, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/paginascsv/cargar" {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `{"id_PAGINA_CSV":""}`)
		}},
		{"non-publication day", []string{"date", "--tomo", "1", "--fecha", "2026-12-20"}, func(w http.ResponseWriter, r *http.Request) {}},
	}
	for _, tt := range tests {
		for _, human := range []bool{false, true} {
			h, srv := newHarness(t, tt.handler)
			args := tt.args
			if human {
				args = append(append([]string{}, args...), "--human")
			}
			code := h.app.Run(context.Background(), args)
			srv.Close()
			if code != ExitNotFound || h.stdout.Len() != 0 || h.stderr.Len() == 0 {
				t.Fatalf("%s human=%v: exit=%d stdout=%q stderr=%q", tt.name, human, code, h.stdout.String(), h.stderr.String())
			}
			if !human && !strings.Contains(h.stderr.String(), `"not_found"`) {
				t.Fatalf("%s: stderr = %s", tt.name, h.stderr.String())
			}
		}
	}
}

func TestSearchDateDesignAndLawFilters(t *testing.T) {
	var body map[string]any
	h, srv := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `[]`)
	})
	defer srv.Close()
	code := h.app.Run(context.Background(), []string{"search", "--tomo", "3", "--fecha-desde", "2026-12-01", "--fecha-hasta", "2026-12-23", "--locarno", "06", "--ley", "4"})
	if code != ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, h.stderr.String())
	}
	want := map[string]string{
		"fechaPublicacionDesde": "2026-12-01", "fechaPublicacionHasta": "2026-12-23",
		"clasificacionLocarno": "06", "selectedLeyId": "4",
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s = %v, want %s", k, body[k], v)
		}
	}

	bad := []struct {
		name string
		args []string
	}{
		{"hasta without desde is ignored upstream", []string{"--tomo", "1", "--text", "x", "--fecha-hasta", "2026-12-23"}},
		{"inverted range", []string{"--tomo", "1", "--fecha-desde", "2026-12-23", "--fecha-hasta", "2026-12-01"}},
		{"malformed date", []string{"--tomo", "1", "--fecha-desde", "23/12/2026"}},
		{"locarno outside tomo 3", []string{"--tomo", "1", "--text", "x", "--locarno", "06"}},
		{"ley outside tomo 3", []string{"--tomo", "2", "--text", "x", "--ley", "4"}},
		{"denominacion on tomo 2", []string{"--tomo", "2", "--denominacion", "bicicleta"}},
		{"denominacion on tomo 3", []string{"--tomo", "3", "--denominacion", "silla"}},
		{"subcapitulo without capitulo", []string{"--tomo", "1", "--text", "x", "--subcapitulo", "36"}},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			h.stderr.Reset()
			before := h.hits.Load()
			if code := h.app.Run(context.Background(), append([]string{"search"}, tt.args...)); code != ExitUsage {
				t.Fatalf("exit=%d stderr=%s", code, h.stderr.String())
			}
			if strings.Contains(h.stderr.String(), "unknown flag") {
				t.Fatalf("flag is not implemented: %s", h.stderr.String())
			}
			if h.hits.Load() != before {
				t.Fatal("rejected search reached the network")
			}
		})
	}
}

func TestSearchPagingAndOrderHelp(t *testing.T) {
	h, srv := newHarness(t, defaultHandler)
	defer srv.Close()
	if code := h.app.Run(context.Background(), []string{"search", "--tomo", "1", "--text", "x", "--inicio", "40", "--fin", "20"}); code != ExitOK {
		t.Fatalf("offset 40 page size 20: exit=%d stderr=%s", code, h.stderr.String())
	}
	h.stdout.Reset()
	h.app.Run(context.Background(), []string{"help", "search"})
	help := strings.ToLower(h.stdout.String())
	for _, want := range []string{"0 = newest first", "1 = oldest first", "page size", "offset"} {
		if !strings.Contains(help, want) {
			t.Errorf("search help missing %q:\n%s", want, help)
		}
	}
}

func TestEchoedInputRedactsSecretsHiddenByBiDi(t *testing.T) {
	const arg = "Bear\u202eer secret123"
	for _, args := range [][]string{{arg}, {"help", arg}, {"help", "-" + arg}, {"latest", "-" + arg}, {"latest", "-" + arg + "=x"}, {"-h", arg}} {
		h, srv := newHarness(t, defaultHandler)
		code := h.app.Run(context.Background(), args)
		srv.Close()
		if code != ExitUsage || strings.Contains(h.stderr.String(), "secret123") {
			t.Errorf("args %q: exit=%d stderr=%s", args, code, h.stderr.String())
		}
	}
}
