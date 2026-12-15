package ui

import "net/http"

// metaResponse is GET /api/v1/meta (Technical Design §6.3): what the page boots from, and the
// mutation token, which only a same-origin page can read.
type metaResponse struct {
	APIVersion    int       `json:"api_version"`
	Product       string    `json:"product"`
	Version       string    `json:"version"`
	BuildID       string    `json:"build_id"`
	SchemaVersion int       `json:"schema_version"`
	DBPath        string    `json:"db_path"`
	Capacity      int       `json:"capacity"`
	UIURL         string    `json:"ui_url"`
	OTLP          otlpAddrs `json:"otlp"`
	Token         string    `json:"token"`
}

type otlpAddrs struct {
	HTTP string  `json:"http"`
	GRPC *string `json:"grpc"` // null when gRPC is disabled
}

// headResponse is GET /api/v1/head: the store's change document, polled by the page. Its cursor
// is the one the agent loop's watch and wait_for_request take.
type headResponse struct {
	APIVersion      int    `json:"api_version"`
	BuildID         string `json:"build_id"`
	DBID            string `json:"db_id"`
	IngestSeq       int64  `json:"ingest_seq"`
	ClearEpoch      int64  `json:"clear_epoch"`
	Count           int    `json:"count"`
	Capacity        int    `json:"capacity"`
	OldestStartedAt *int64 `json:"oldest_started_at"` // unix ns; null when the buffer is empty
	NewestStartedAt *int64 `json:"newest_started_at"`
	Cursor          string `json:"cursor"`
}

func (s *server) meta(w http.ResponseWriter, _ *http.Request) {
	schema, err := s.o.Store.SchemaVersion()
	if err != nil {
		s.storeUnavailable(w, err)
		return
	}
	var grpc *string
	if s.o.OTLPGRPCAddr != "" {
		grpc = &s.o.OTLPGRPCAddr
	}
	writeJSON(w, metaResponse{
		APIVersion:    apiVersion,
		Product:       "rewynd",
		Version:       s.o.Version,
		BuildID:       s.o.BuildID,
		SchemaVersion: schema,
		DBPath:        s.o.DBPath,
		Capacity:      s.o.Capacity,
		UIURL:         "http://" + s.o.UIAddr + "/",
		OTLP:          otlpAddrs{HTTP: s.o.OTLPHTTPAddr, GRPC: grpc},
		Token:         s.token,
	})
}

func (s *server) head(w http.ResponseWriter, _ *http.Request) {
	h, err := s.o.Store.Head()
	if err != nil {
		s.storeUnavailable(w, err)
		return
	}
	writeJSON(w, headResponse{
		APIVersion:      apiVersion,
		BuildID:         s.o.BuildID,
		DBID:            h.DBID,
		IngestSeq:       h.IngestSeq,
		ClearEpoch:      h.ClearEpoch,
		Count:           h.Count,
		Capacity:        s.o.Capacity, // what the core prunes to, as meta reports it
		OldestStartedAt: h.OldestStartedAt,
		NewestStartedAt: h.NewestStartedAt,
		Cursor:          h.Cursor,
	})
}

// storeUnavailable answers a failed store read with the database's path and the error, so the
// page can say "rewynd cannot read its database at <path>: <error>" (REQ-073).
func (s *server) storeUnavailable(w http.ResponseWriter, err error) {
	writeProblem(w, slugStoreUnavailable, err.Error(), map[string]any{"db_path": s.o.DBPath})
}
