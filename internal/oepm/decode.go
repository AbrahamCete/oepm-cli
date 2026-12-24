package oepm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/AbrahamCete/oepm-cli/internal/jsonx"
)

const (
	maxResponseDepth        = 32
	maxResponseTokens       = 600000
	maxResponseMembers      = 250000
	maxResponseObjectKeys   = 256
	maxResponseKeyBytes     = 1024
	maxResponseAggregateKey = 4 << 20
	maxResponseNumberBytes  = 128
)

var (
	publicationReservedKeys = []string{
		"id", "fechaPublicacion", "idPdfUcm", "idXmlUcm", "tomo", "idHtmlUcm", "idTxtUcm",
	}
	anotacionReservedKeys = []string{
		"tipoAnotaciones", "totales", "id", "id_TIPO_ANOTACION", "nif_TITULARES",
		"nif_REPRESENTANTES_AGENTES", "nombre_SOLICITANTE", "nombre_TITULAR", "nombre_RECURRENTE",
		"tomo", "id_PAGINA_CSV", "persona", "ipc", "nombre_REPRESENTANTE", "ci_SOLICITUDES",
		"ci_CONCESIONES", "ci_FIGURATIVOS", "denominaciones_SOLICITUDES", "numero_PUBLICACION",
		"ci_LOCARNO", "fecha_PUBLICACION", "num_EXPEDIENTE", "modalidad", "xml_ANOTACION",
	}
	paginaReservedKeys = []string{"id_PAGINA", "id_DOCUMENTO_UCM", "id"}
)

func validateUpstreamJSON(ctx context.Context, raw []byte, reserved []string) error {
	opts := jsonx.Options{
		MaxBytes:             maxResponseBytes,
		MaxDepth:             maxResponseDepth,
		MaxTokens:            maxResponseTokens,
		MaxKeys:              maxResponseObjectKeys,
		MaxTotalMembers:      maxResponseMembers,
		MaxKeyBytes:          maxResponseKeyBytes,
		MaxAggregateKeyBytes: maxResponseAggregateKey,
		MaxNumberBytes:       maxResponseNumberBytes,
		ReservedKeys:         reserved,
	}
	if err := jsonx.Validate(ctx, raw, opts); err != nil {
		return &UpstreamError{Message: "OEPM response failed JSON safety validation: " + err.Error()}
	}
	return nil
}

type apiAnotacion struct {
	Totales json.RawMessage `json:"totales"`
	Anotacion
}

type apiPaginaCSV struct {
	IDPagina       *string `json:"id_PAGINA"`
	IDDocumentoUCM *string `json:"id_DOCUMENTO_UCM"`
	ID             *string `json:"id"`
}

// decodePublication decodes a publication object and checks that it describes the
// requested Tomo and references at least one document.
func decodePublication(trimmed []byte, tomo int) (*Publication, error) {
	var pub Publication
	if trimmed[0] != '{' || json.Unmarshal(trimmed, &pub) != nil {
		return nil, &UpstreamError{Message: "OEPM publication response had an unexpected shape"}
	}
	if pub.Tomo == nil || *pub.Tomo != tomo {
		return nil, &UpstreamError{Message: "OEPM publication response does not match the requested tomo"}
	}
	for _, id := range []*string{pub.IDPdfUcm, pub.IDXmlUcm, pub.IDHtmlUcm, pub.IDTxtUcm} {
		if !isBlank(id) {
			return &pub, nil
		}
	}
	return nil, &UpstreamError{Message: "OEPM publication response references no documents"}
}

func isBlank(s *string) bool { return s == nil || strings.TrimSpace(*s) == "" }

// Latest fetches /ultimasPublicaciones?tomo=N.
func (c *Client) Latest(ctx context.Context, tomo int) (*LatestResult, error) {
	if err := ValidateTomo(tomo); err != nil {
		return nil, err
	}
	body, err := c.getJSON(ctx, "/ultimasPublicaciones", values("tomo", fmt.Sprintf("%d", tomo)), "ultimasPublicaciones")
	if err != nil {
		return nil, err
	}
	trimmed := jsonx.TrimWS(body)
	if len(trimmed) == 0 {
		return nil, &UpstreamError{Message: "OEPM returned an empty latest publication response"}
	}
	if err := validateUpstreamJSON(ctx, trimmed, publicationReservedKeys); err != nil {
		return nil, err
	}
	pub, err := decodePublication(trimmed, tomo)
	if err != nil {
		return nil, err
	}
	if pub.ID == nil || *pub.ID <= 0 || pub.FechaPublicacion == nil {
		return nil, &UpstreamError{Message: "OEPM latest publication response is missing its id or date"}
	}
	if _, err := ValidateISODate(*pub.FechaPublicacion); err != nil {
		return nil, &UpstreamError{Message: "OEPM latest publication response has an invalid date"}
	}
	return &LatestResult{
		Tomo:        tomo,
		Publication: *pub,
		Source:      makeSource("BOPI latest publication", "/ultimasPublicaciones", c.Loopback()),
	}, nil
}

// ByDate fetches /publicacionesBopiTomoYFecha/<tomo>/<DD-MM-YYYY> from an ISO date.
// It returns NotFoundError when OEPM published no bulletin that day.
func (c *Client) ByDate(ctx context.Context, tomo int, isoDate string) (*DateResult, error) {
	if err := ValidateTomo(tomo); err != nil {
		return nil, err
	}
	iso, err := ValidateISODate(isoDate)
	if err != nil {
		return nil, err
	}
	oepmDate, err := FormatOEPMDate(iso)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/publicacionesBopiTomoYFecha/%d/%s", tomo, oepmDate)
	body, err := c.lookupJSON(ctx, path, nil, "publicacionesBopiTomoYFecha")
	if err != nil {
		return nil, err
	}
	trimmed := jsonx.TrimWS(body)
	if len(trimmed) == 0 || jsonx.IsNull(trimmed) {
		return nil, &NotFoundError{Message: fmt.Sprintf("OEPM has no Tomo %d publication for %s", tomo, iso)}
	}
	if err := validateUpstreamJSON(ctx, trimmed, publicationReservedKeys); err != nil {
		return nil, err
	}
	pub, err := decodePublication(trimmed, tomo)
	if err != nil {
		return nil, err
	}
	// This route returns null id and fechaPublicacion for every real bulletin, so a date
	// is checked only when present.
	if pub.FechaPublicacion != nil && *pub.FechaPublicacion != iso {
		return nil, &UpstreamError{Message: "OEPM publication response does not match the requested date"}
	}
	return &DateResult{
		Tomo:        tomo,
		Fecha:       iso,
		FechaOEPM:   oepmDate,
		Found:       true,
		Publication: pub,
		Source:      makeSource("BOPI publication by date", "/publicacionesBopiTomoYFecha/{tomo}/{fecha}", c.Loopback()),
	}, nil
}

// Search runs the read-only POST /buscarAnotaciones query with the complete schema payload.
func (c *Client) Search(ctx context.Context, f SearchFilters) (*SearchResult, error) {
	if err := ValidateSearchFilters(f); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(BuildSearchBody(f))
	if err != nil {
		return nil, &UpstreamError{Message: "failed to encode OEPM search payload"}
	}
	query := values(
		"inicio", fmt.Sprintf("%d", f.Inicio),
		"fin", fmt.Sprintf("%d", f.Fin),
		"columna", "fecha_PUBLICACION",
		"orden", fmt.Sprintf("%d", f.Orden),
	)
	body, err := c.postReadOnlyJSON(ctx, "/buscarAnotaciones", query, payload, "buscarAnotaciones")
	if err != nil {
		return nil, err
	}
	trimmed := jsonx.TrimWS(body)
	if len(trimmed) == 0 {
		return nil, &UpstreamError{Message: "OEPM returned an empty search response"}
	}
	if err := validateUpstreamJSON(ctx, trimmed, anotacionReservedKeys); err != nil {
		return nil, err
	}
	var rows []apiAnotacion
	if trimmed[0] != '[' || json.Unmarshal(trimmed, &rows) != nil {
		return nil, &UpstreamError{Message: "OEPM search response had an unexpected shape"}
	}
	registros := make([]Anotacion, 0, len(rows))
	for _, row := range rows {
		if isBlank(row.ID) {
			return nil, &UpstreamError{Message: "OEPM search response contained a record without an id"}
		}
		if !isBlank(row.Tomo) && strings.TrimSpace(*row.Tomo) != strconv.Itoa(f.Tomo) {
			return nil, &UpstreamError{Message: "OEPM search response contained a record from another tomo"}
		}
		registros = append(registros, row.Anotacion)
	}
	return &SearchResult{
		Tomo:      f.Tomo,
		Inicio:    f.Inicio,
		Fin:       f.Fin,
		Orden:     f.Orden,
		Totales:   consistentTotal(rows, f.Inicio),
		Devueltos: len(registros),
		Registros: registros,
		Source:    makeSource("BOPI annotations search", "/buscarAnotaciones", c.Loopback()),
	}, nil
}

// consistentTotal returns the total repeated on every row. It returns nil when rows
// disagree or the value cannot hold the rows already seen, rather than guessing.
func consistentTotal(rows []apiAnotacion, offset int) *int {
	var total *int
	for _, row := range rows {
		n := jsonx.ParseOptionalInt(row.Totales)
		if n == nil {
			continue
		}
		if total != nil && *total != *n {
			return nil
		}
		total = n
	}
	if total == nil || *total-len(rows) < offset {
		return nil
	}
	return total
}

// Catalog fetches chapters/modalities (and Tomo 3 laws) for a Tomo.
func (c *Client) Catalog(ctx context.Context, tomo int) (*CatalogResult, error) {
	if err := ValidateTomo(tomo); err != nil {
		return nil, err
	}
	res := &CatalogResult{
		Tomo:   tomo,
		Source: makeSource("BOPI catalog", fmt.Sprintf("/capitulosTomo%d+modalidadesTomo%d", tomo, tomo), c.Loopback()),
	}
	if tomo == 3 {
		leyesBody, err := c.getJSON(ctx, "/leyesTomo3", nil, "leyesTomo3")
		if err != nil {
			return nil, err
		}
		leyes, err := decodeOrderedCatalogObject(ctx, leyesBody, "leyesTomo3")
		if err != nil {
			return nil, err
		}
		res.Leyes = leyes
		for _, ley := range leyes {
			if !isSafeCatalogID(ley.ID) {
				return nil, &UpstreamError{Message: "OEPM leyesTomo3 response contained an invalid law identifier"}
			}
			chBody, err := c.getJSON(ctx, "/capitulosTomo3", values("leyId", ley.ID), "capitulosTomo3")
			if err != nil {
				return nil, err
			}
			chapters, err := decodeCatalogArray(ctx, chBody, "capitulosTomo3")
			if err != nil {
				return nil, err
			}
			for i := range chapters {
				chapters[i].LeyID = ley.ID
			}
			res.Capitulos = append(res.Capitulos, chapters...)
		}
	} else {
		chPath := fmt.Sprintf("/capitulosTomo%d", tomo)
		chBody, err := c.getJSON(ctx, chPath, nil, fmt.Sprintf("capitulosTomo%d", tomo))
		if err != nil {
			return nil, err
		}
		chapters, err := decodeCatalogArray(ctx, chBody, fmt.Sprintf("capitulosTomo%d", tomo))
		if err != nil {
			return nil, err
		}
		res.Capitulos = chapters
	}
	modPath := fmt.Sprintf("/modalidadesTomo%d", tomo)
	modBody, err := c.getJSON(ctx, modPath, nil, fmt.Sprintf("modalidadesTomo%d", tomo))
	if err != nil {
		return nil, err
	}
	modalidades, err := decodeOrderedCatalogObject(ctx, modBody, fmt.Sprintf("modalidadesTomo%d", tomo))
	if err != nil {
		return nil, err
	}
	res.Modalidades = modalidades
	return res, nil
}

// checkCVEPublication interprets the /buscarPublicacionesCve object. OEPM answers HTTP 200
// with {"id_PAGINA_CSV":""} for an unknown CVE.
func checkCVEPublication(trimmed []byte) error {
	var fields map[string]json.RawMessage
	if trimmed[0] != '{' || json.Unmarshal(trimmed, &fields) != nil {
		return &UpstreamError{Message: "OEPM CVE lookup response had an unexpected shape"}
	}
	raw, ok := fields["id_PAGINA_CSV"]
	if !ok && len(fields) > 0 {
		return &UpstreamError{Message: "OEPM CVE lookup response is missing id_PAGINA_CSV"}
	}
	raw = jsonx.TrimWS(raw)
	if len(raw) > 0 && (raw[0] == '{' || raw[0] == '[' || raw[0] == 't' || raw[0] == 'f') {
		return &UpstreamError{Message: "OEPM CVE lookup response had an unexpected shape"}
	}
	if strings.TrimSpace(rawScalarToString(raw)) == "" {
		return errCVENotFound()
	}
	return nil
}

func errCVENotFound() error {
	return &NotFoundError{Message: "OEPM could not find a publication for the requested CVE"}
}

// CVE verifies a BOPI CVE via buscarPublicacionesCve and paginascsv/cargar.
func (c *Client) CVE(ctx context.Context, cve string) (*CVEResult, error) {
	if err := ValidateCVE(cve); err != nil {
		return nil, err
	}
	pubPath := "/buscarPublicacionesCve/" + cve
	body, err := c.lookupJSON(ctx, pubPath, nil, "buscarPublicacionesCve")
	if err != nil {
		var up *UpstreamError
		if asUpstream(err, &up) && up.StatusCode == 400 {
			return nil, errCVENotFound()
		}
		return nil, err
	}
	trimmed := jsonx.TrimWS(body)
	if len(trimmed) == 0 {
		return nil, errCVENotFound()
	}
	if err := validateUpstreamJSON(ctx, trimmed, []string{"id_PAGINA_CSV"}); err != nil {
		return nil, err
	}
	if err := checkCVEPublication(trimmed); err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, &UpstreamError{Message: "OEPM CVE lookup response was malformed"}
	}
	payload, err := json.Marshal(struct {
		PaginaCVE string `json:"pagina_CVE"`
	}{PaginaCVE: cve})
	if err != nil {
		return nil, &UpstreamError{Message: "failed to encode OEPM page lookup payload"}
	}
	pagesBody, err := c.postReadOnlyJSON(ctx, "/paginascsv/cargar", nil, payload, "paginascsv/cargar")
	if err != nil {
		return nil, err
	}
	pagesTrimmed := jsonx.TrimWS(pagesBody)
	if len(pagesTrimmed) == 0 {
		return nil, &UpstreamError{Message: "OEPM returned an empty page lookup response"}
	}
	if err := validateUpstreamJSON(ctx, pagesTrimmed, paginaReservedKeys); err != nil {
		return nil, err
	}
	var pages []apiPaginaCSV
	if pagesTrimmed[0] != '[' || json.Unmarshal(pagesTrimmed, &pages) != nil {
		return nil, &UpstreamError{Message: "OEPM page lookup response had an unexpected shape"}
	}
	if len(pages) == 0 {
		return nil, errCVENotFound()
	}
	outPages := make([]PaginaCSV, 0, len(pages))
	for _, p := range pages {
		if p.IDPagina == nil || *p.IDPagina != cve {
			return nil, &UpstreamError{Message: "OEPM page lookup response does not match the requested CVE"}
		}
		outPages = append(outPages, PaginaCSV(p))
	}
	return &CVEResult{
		CVE:         cve,
		Publicacion: json.RawMessage(append([]byte(nil), compact.Bytes()...)),
		Paginas:     outPages,
		Source:      makeSource("BOPI CVE verification", "/buscarPublicacionesCve/{cve}+/paginascsv/cargar", c.Loopback()),
	}, nil
}

// PDFInfo resolves a numeric publication id to its CVE via /visorPdfInfo.
func (c *Client) PDFInfo(ctx context.Context, id int64) (string, error) {
	if id <= 0 {
		return "", &ValidationError{Message: "id must be a positive integer"}
	}
	body, err := c.lookupJSON(ctx, "/visorPdfInfo", values("id", fmt.Sprintf("%d", id)), "visorPdfInfo")
	if err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return "", &NotFoundError{Message: "OEPM returned no CVE for the requested publication id"}
	}
	if strings.ContainsAny(trimmed, "\r\n\t") || len(trimmed) > 128 {
		return "", &UpstreamError{Message: "OEPM visorPdfInfo response had an unexpected shape"}
	}
	return trimmed, nil
}

func asUpstream(err error, target **UpstreamError) bool {
	for err != nil {
		if u, ok := err.(*UpstreamError); ok {
			*target = u
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func isSafeCatalogID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func values(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func decodeCatalogArray(ctx context.Context, body []byte, action string) ([]CatalogEntry, error) {
	trimmed := jsonx.TrimWS(body)
	if len(trimmed) == 0 {
		return nil, &UpstreamError{Message: "OEPM returned an empty catalog response for " + action}
	}
	if err := validateUpstreamJSON(ctx, trimmed, nil); err != nil {
		return nil, err
	}
	if trimmed[0] != '[' {
		return nil, &UpstreamError{Message: "OEPM catalog response for " + action + " had an unexpected shape"}
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(trimmed, &elems); err != nil {
		return nil, &UpstreamError{Message: "OEPM catalog response for " + action + " had an unexpected shape"}
	}
	out := make([]CatalogEntry, 0, len(elems))
	for _, elem := range elems {
		pairs, err := decodeOrderedPairs(elem)
		if err != nil {
			return nil, &UpstreamError{Message: "OEPM catalog response for " + action + " had an unexpected shape"}
		}
		if kind, ok := combineKeyValuePair(pairs); ok {
			out = append(out, kind)
			continue
		}
		for _, p := range pairs {
			out = append(out, CatalogEntry{ID: p.key, Label: p.val})
		}
	}
	return out, nil
}

func decodeOrderedCatalogObject(ctx context.Context, body []byte, action string) ([]CatalogEntry, error) {
	trimmed := jsonx.TrimWS(body)
	if len(trimmed) == 0 {
		return nil, &UpstreamError{Message: "OEPM returned an empty catalog response for " + action}
	}
	if err := validateUpstreamJSON(ctx, trimmed, nil); err != nil {
		return nil, err
	}
	if trimmed[0] != '{' {
		return nil, &UpstreamError{Message: "OEPM catalog response for " + action + " had an unexpected shape"}
	}
	pairs, err := decodeOrderedPairs(trimmed)
	if err != nil {
		return nil, &UpstreamError{Message: "OEPM catalog response for " + action + " had an unexpected shape"}
	}
	out := make([]CatalogEntry, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, CatalogEntry{ID: p.key, Label: p.val})
	}
	return out, nil
}

type orderedPair struct{ key, val string }

func combineKeyValuePair(pairs []orderedPair) (CatalogEntry, bool) {
	if len(pairs) != 2 {
		return CatalogEntry{}, false
	}
	var value, key string
	var hasValue, hasKey bool
	for _, p := range pairs {
		switch p.key {
		case "value":
			value, hasValue = p.val, true
		case "key":
			key, hasKey = p.val, true
		}
	}
	if hasValue && hasKey {
		return CatalogEntry{ID: key, Label: value}, true
	}
	return CatalogEntry{}, false
}

func decodeOrderedPairs(raw []byte) ([]orderedPair, error) {
	dec := json.NewDecoder(bytes.NewReader(jsonx.TrimWS(raw)))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("expected object")
	}
	var pairs []orderedPair
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("expected string key")
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		pairs = append(pairs, orderedPair{key: key, val: rawScalarToString(val)})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return pairs, nil
}

func rawScalarToString(raw json.RawMessage) string {
	trimmed := jsonx.TrimWS(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
	}
	return string(trimmed)
}
