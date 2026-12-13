package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"time"

	"project_sem/internal/application"
	"project_sem/internal/domain"
)

type Options struct {
	RequestTimeout time.Duration
	ArchiveBytes   int64
	BodyBytes      int64
}

type Handler struct {
	importPrices application.ImportPrices
	exportPrices application.ExportPrices
	logger       *slog.Logger
	options      Options
}

func NewHandler(importPrices application.ImportPrices, exportPrices application.ExportPrices, logger *slog.Logger, options Options) http.Handler {
	handler := Handler{importPrices, exportPrices, logger, options}
	mux := http.NewServeMux()
	mux.Handle("/api/v0/prices", handler)
	return mux
}

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), h.options.RequestTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	switch r.Method {
	case http.MethodPost:
		h.post(w, r)
	case http.MethodGet:
		h.get(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

type importResponse struct {
	TotalCount      int         `json:"total_count"`
	DuplicatesCount int64       `json:"duplicates_count"`
	TotalItems      int64       `json:"total_items"`
	TotalCategories int64       `json:"total_categories"`
	TotalPrice      json.Number `json:"total_price"`
}

func (h Handler) post(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		h.writeFailure(w, r, application.ErrArchiveType, "import")
		return
	}
	kind, err := archiveType(query)
	if err != nil {
		h.writeFailure(w, r, err, "import")
		return
	}
	archive, err := h.readUpload(w, r)
	if err != nil {
		h.writeFailure(w, r, err, "upload")
		return
	}
	stats, err := h.importPrices.Execute(r.Context(), application.ImportInput{Archive: archive, Format: kind})
	if err != nil {
		h.writeFailure(w, r, err, "import")
		return
	}
	h.writeJSON(w, http.StatusOK, importResponse{
		TotalCount:      stats.TotalCount,
		DuplicatesCount: stats.DuplicatesCount,
		TotalItems:      stats.TotalItems,
		TotalCategories: stats.TotalCategories,
		TotalPrice:      json.Number(stats.TotalPrice),
	})
}

func archiveType(query url.Values) (application.ArchiveFormat, error) {
	values, exists := query["type"]
	if !exists {
		return application.ZIP, nil
	}
	if len(values) != 1 {
		return "", application.ErrArchiveType
	}
	return application.ParseArchiveFormat(values[0])
}

var errUpload = errors.New("invalid archive upload")

func (h Handler) readUpload(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.ContentLength > h.options.BodyBytes {
		return nil, application.ErrLimit
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.options.BodyBytes)
	defer r.Body.Close()
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		return h.readArchive(r.Body)
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, errUpload
	}
	if mediaType != "multipart/form-data" {
		return h.readArchive(r.Body)
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, errUpload
	}
	part, err := reader.NextRawPart()
	if err != nil {
		return nil, classifyUpload(err)
	}
	if part.FormName() != "file" || part.FileName() == "" {
		return nil, errUpload
	}
	data, err := h.readArchive(part)
	if err != nil {
		return nil, err
	}
	if err := part.Close(); err != nil {
		return nil, classifyUpload(err)
	}
	if _, err := reader.NextRawPart(); err != io.EOF {
		return nil, classifyUpload(err)
	}
	// Count any bytes following the closing boundary towards the body limit.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return nil, classifyUpload(err)
	}
	return data, nil
}

func (h Handler) readArchive(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, h.options.ArchiveBytes+1))
	if int64(len(data)) > h.options.ArchiveBytes {
		return nil, application.ErrLimit
	}
	if err != nil {
		return nil, classifyUpload(err)
	}
	return data, nil
}

func classifyUpload(err error) error {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		return application.ErrLimit
	}
	return errUpload
}

func parseFilters(raw string) (application.ExportInput, error) {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return application.ExportInput{}, application.ErrFilters
	}
	for _, field := range []struct {
		name string
		err  error
	}{
		{"start", domain.ErrDate},
		{"end", domain.ErrDate},
		{"min", domain.ErrPriceBound},
		{"max", domain.ErrPriceBound},
	} {
		if values, exists := query[field.name]; exists && (len(values) != 1 || values[0] == "") {
			return application.ExportInput{}, field.err
		}
	}
	return application.NewExportInput(query.Get("start"), query.Get("end"), query.Get("min"), query.Get("max"))
}

func (h Handler) get(w http.ResponseWriter, r *http.Request) {
	filters, err := parseFilters(r.URL.RawQuery)
	if err != nil {
		h.writeFailure(w, r, err, "export")
		return
	}
	file, err := os.CreateTemp("", "prices-*.zip")
	if err != nil {
		h.logger.ErrorContext(r.Context(), "could not create prices export file")
		h.writeError(w, http.StatusInternalServerError, "could not prepare export")
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()

	if err := h.exportPrices.Execute(r.Context(), filters, file); err != nil {
		h.writeFailure(w, r, err, "export")
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		h.logger.ErrorContext(r.Context(), "could not seek prices export file")
		h.writeError(w, http.StatusInternalServerError, "could not prepare export")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="data.zip"`)
	if _, err := io.Copy(w, file); err != nil {
		h.logger.WarnContext(r.Context(), "prices export response interrupted")
	}
}

func (h Handler) writeFailure(w http.ResponseWriter, r *http.Request, err error, operation string) {
	switch {
	case errors.Is(err, application.ErrLimit):
		h.writeError(w, http.StatusRequestEntityTooLarge, application.ErrLimit.Error())
	case errors.Is(err, application.ErrArchive):
		h.writeError(w, http.StatusBadRequest, application.ErrArchive.Error())
	case errors.Is(err, application.ErrArchiveType):
		h.writeError(w, http.StatusBadRequest, application.ErrArchiveType.Error())
	case errors.Is(err, application.ErrCSV):
		h.writeError(w, http.StatusBadRequest, application.ErrCSV.Error())
	case errors.Is(err, domain.ErrDateRange):
		h.writeError(w, http.StatusBadRequest, domain.ErrDateRange.Error())
	case errors.Is(err, domain.ErrPriceRange):
		h.writeError(w, http.StatusBadRequest, domain.ErrPriceRange.Error())
	case errors.Is(err, domain.ErrDate):
		h.writeError(w, http.StatusBadRequest, domain.ErrDate.Error())
	case errors.Is(err, domain.ErrPriceBound):
		h.writeError(w, http.StatusBadRequest, domain.ErrPriceBound.Error())
	case errors.Is(err, domain.ErrPriceBoundRange):
		h.writeError(w, http.StatusBadRequest, domain.ErrPriceBoundRange.Error())
	case errors.Is(err, application.ErrFilters):
		h.writeError(w, http.StatusBadRequest, application.ErrFilters.Error())
	case errors.Is(err, errUpload):
		h.writeError(w, http.StatusBadRequest, errUpload.Error())
	default:
		h.logger.ErrorContext(r.Context(), "prices request failed", "operation", operation)
		message := "could not import prices"
		if operation == "export" {
			message = application.ErrExport.Error()
		}
		h.writeError(w, http.StatusInternalServerError, message)
	}
}

func (h Handler) writeError(w http.ResponseWriter, status int, message string) {
	h.writeJSON(w, status, map[string]string{"error": message})
}

func (h Handler) writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.Warn("could not write JSON response", "status", status)
	}
}
