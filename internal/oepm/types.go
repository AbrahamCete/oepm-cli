// Package oepm implements a hardened, strictly read-only client for the official
// OEPM BOPI REST API (sede.oepm.gob.es/apibopiweb).
package oepm

import (
	"encoding/json"
	"time"
)

const (
	// DefaultBaseURL is the official OEPM BOPI REST API base URL.
	DefaultBaseURL = "https://sede.oepm.gob.es/apibopiweb"

	// DefaultTimeout bounds one command or tool call. Live unindexed searches (for example
	// a CIP-only query) were observed to take up to 48 seconds.
	DefaultTimeout = 60 * time.Second

	// UserAgent is the honest descriptive User-Agent required by OEPM etiquette.
	UserAgent = "oepm-cli/0.1 (+https://github.com/AbrahamCete/oepm-cli)"

	// AttributionText is the attribution required by the OEPM reuse notice.
	AttributionText = "Origen de los datos: Oficina Española de Patentes y Marcas"
	// LicenseURL is the canonical OEPM legal notice / reuse conditions page.
	LicenseURL = "https://sede.oepm.gob.es/eSede/datos/es/aviso-legal/"

	// TransportLocalLoopbackOverride marks responses obtained through OEPM_BASE_URL.
	TransportLocalLoopbackOverride = "local_loopback_override"
)

// SourceAttribution exposes provenance and reuse attribution for every response.
type SourceAttribution struct {
	Provider    string `json:"provider"`
	Dataset     string `json:"dataset"`
	Endpoint    string `json:"endpoint"`
	License     string `json:"license"`
	Attribution string `json:"attribution"`
	URL         string `json:"url"`
	Transport   string `json:"transport,omitempty"`
}

func makeSource(dataset, endpoint string, loopback bool) SourceAttribution {
	transport := ""
	if loopback {
		transport = TransportLocalLoopbackOverride
	}
	return SourceAttribution{
		Provider:    "OEPM (Oficina Española de Patentes y Marcas)",
		Dataset:     dataset,
		Endpoint:    endpoint,
		License:     LicenseURL,
		Attribution: AttributionText,
		URL:         LicenseURL,
		Transport:   transport,
	}
}

// Publication is the BOPI publication metadata returned by the OEPM API.
type Publication struct {
	ID               *int64  `json:"id"`
	FechaPublicacion *string `json:"fechaPublicacion"`
	IDPdfUcm         *string `json:"idPdfUcm"`
	IDXmlUcm         *string `json:"idXmlUcm"`
	Tomo             *int    `json:"tomo"`
	IDHtmlUcm        *string `json:"idHtmlUcm"`
	IDTxtUcm         *string `json:"idTxtUcm"`
}

// LatestResult is the normalized response for /ultimasPublicaciones.
type LatestResult struct {
	Tomo        int               `json:"tomo"`
	Publication Publication       `json:"publication"`
	Source      SourceAttribution `json:"source"`
}

// DateResult is the normalized response for /publicacionesBopiTomoYFecha.
type DateResult struct {
	Tomo        int               `json:"tomo"`
	Fecha       string            `json:"fecha"`
	FechaOEPM   string            `json:"fechaOEPM"`
	Found       bool              `json:"found"`
	Publication *Publication      `json:"publication,omitempty"`
	Source      SourceAttribution `json:"source"`
}

// Anotacion preserves every raw search record field verbatim (nullable strings remain null).
type Anotacion struct {
	TipoAnotaciones           *string `json:"tipoAnotaciones"`
	ID                        *string `json:"id"`
	IDTipoAnotacion           *string `json:"id_TIPO_ANOTACION"`
	NifTitulares              *string `json:"nif_TITULARES"`
	NifRepresentantesAgentes  *string `json:"nif_REPRESENTANTES_AGENTES"`
	NombreSolicitante         *string `json:"nombre_SOLICITANTE"`
	NombreTitular             *string `json:"nombre_TITULAR"`
	NombreRecurrente          *string `json:"nombre_RECURRENTE"`
	Tomo                      *string `json:"tomo"`
	IDPaginaCSV               *string `json:"id_PAGINA_CSV"`
	Persona                   *string `json:"persona"`
	IPC                       *string `json:"ipc"`
	NombreRepresentante       *string `json:"nombre_REPRESENTANTE"`
	CISolicitudes             *string `json:"ci_SOLICITUDES"`
	CIConcesiones             *string `json:"ci_CONCESIONES"`
	CIFigurativos             *string `json:"ci_FIGURATIVOS"`
	DenominacionesSolicitudes *string `json:"denominaciones_SOLICITUDES"`
	NumeroPublicacion         *string `json:"numero_PUBLICACION"`
	CILocarno                 *string `json:"ci_LOCARNO"`
	FechaPublicacion          *string `json:"fecha_PUBLICACION"`
	NumExpediente             *string `json:"num_EXPEDIENTE"`
	Modalidad                 *string `json:"modalidad"`
	XmlAnotacion              *string `json:"xml_ANOTACION"`
}

// SearchFilters are the validated user-facing search criteria.
type SearchFilters struct {
	Tomo            int
	Texto           string
	Denominacion    string
	Titular         string
	Inventor        string
	NumeroSolicitud string
	Modalidad       string
	Capitulo        string
	Subcapitulo     string
	Niza            string
	CIP             string
	Viena           []string
	Locarno         string
	Ley             string
	FechaDesde      string // ISO YYYY-MM-DD
	FechaHasta      string // ISO YYYY-MM-DD; OEPM ignores it without FechaDesde
	Inicio          int    // zero-based row offset
	Fin             int    // page size, despite the upstream name
	Orden           int    // 0 = newest first, 1 = oldest first
}

// BusquedaAnotacionBody mirrors the complete /v3/api-docs BusquedaAnotacionBody schema.
// Every schema field is serialized (no omitempty): OEPM silently returns [] for partial payloads.
// The schema declares two subchapter fields; OEPM honours only selectedsubCapituloId.
type BusquedaAnotacionBody struct {
	Tomo                  string   `json:"tomo"`
	TextoBusqueda         string   `json:"textoBusqueda"`
	NumeroSolicitud       string   `json:"numeroSolicitud"`
	FechaPublicacionDesde string   `json:"fechaPublicacionDesde"`
	FechaPublicacionHasta string   `json:"fechaPublicacionHasta"`
	SolicitanteTitular    string   `json:"solicitanteTitular"`
	AgenteRepresentante   string   `json:"agenteRepresentante"`
	CodigoAgente          string   `json:"codigoAgente"`
	Recurrente            string   `json:"recurrente"`
	Denominacion          string   `json:"denominacion"`
	DenominacionTexto     string   `json:"denominacionTexto"`
	NumeroPrioridad       string   `json:"numeroPrioridad"`
	ProductosServicios    string   `json:"productosServicios"`
	ClasificacionNiza     string   `json:"clasificacionNiza"`
	ElementoFigurativo    string   `json:"elementoFigurativo"`
	ClasificacionViena    []string `json:"clasificacionViena"`
	SelectedModalidadID   string   `json:"selectedModalidadId"`
	SelectedCapituloID    string   `json:"selectedCapituloId"`
	SelectedSubcapituloID string   `json:"selectedSubcapituloId"`
	SelectedApartadoID    string   `json:"selectedApartadoId"`
	SelectedSubapartadoID string   `json:"selectedSubapartadoId"`
	SelectedLeyID         string   `json:"selectedLeyId"`
	NumeroPublicacion     string   `json:"numeroPublicacion"`
	Inventor              string   `json:"inventor"`
	FechaPrioridad        string   `json:"fechaPrioridad"`
	ClasificacionCIP      string   `json:"clasificacionCIP"`
	Disenador             string   `json:"disenador"`
	ClasificacionLocarno  string   `json:"clasificacionLocarno"`
	SelectedsubCapituloID string   `json:"selectedsubCapituloId"`
}

// SearchResult is the normalized /buscarAnotaciones response.
type SearchResult struct {
	Tomo      int               `json:"tomo"`
	Inicio    int               `json:"inicio"`
	Fin       int               `json:"fin"`
	Orden     int               `json:"orden"`
	Totales   *int              `json:"totales,omitempty"`
	Devueltos int               `json:"devueltos"`
	Registros []Anotacion       `json:"registros"`
	Source    SourceAttribution `json:"source"`
}

// CatalogEntry is one chapter, modality, or law entry.
type CatalogEntry struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	LeyID string `json:"leyId,omitempty"`
}

// CatalogResult is the normalized catalog for a Tomo.
type CatalogResult struct {
	Tomo        int               `json:"tomo"`
	Leyes       []CatalogEntry    `json:"leyes,omitempty"`
	Capitulos   []CatalogEntry    `json:"capitulos"`
	Modalidades []CatalogEntry    `json:"modalidades"`
	Source      SourceAttribution `json:"source"`
}

// PaginaCSV preserves one /paginascsv/cargar record.
type PaginaCSV struct {
	IDPagina       *string `json:"id_PAGINA"`
	IDDocumentoUCM *string `json:"id_DOCUMENTO_UCM"`
	ID             *string `json:"id"`
}

// CVEResult is the normalized CVE verification result.
type CVEResult struct {
	CVE         string            `json:"cve"`
	Publicacion json.RawMessage   `json:"publication"`
	Paginas     []PaginaCSV       `json:"paginas"`
	Source      SourceAttribution `json:"source"`
}

// ValidationError indicates invalid CLI/MCP input or configuration (exit code 2).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// NotFoundError indicates a requested publication/CVE was not found (exit code 3).
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string { return e.Message }

// UpstreamError indicates an upstream/network/response failure (exit code 1).
type UpstreamError struct {
	StatusCode int
	Blocked    bool
	RetryAfter string
	Message    string
}

func (e *UpstreamError) Error() string { return e.Message }
