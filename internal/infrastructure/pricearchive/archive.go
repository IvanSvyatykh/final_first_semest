package pricearchive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	"project_sem/internal/application"
)

type Limits struct {
	ArchiveBytes, ExpandedBytes int64
	Entries, Records            int
}

type Archive struct{ limits Limits }

func New(limits Limits) Archive { return Archive{limits: limits} }

func header() []string { return []string{"id", "name", "category", "price", "create_date"} }

type contextReader struct {
	ctx    context.Context
	source io.Reader
}

func (r contextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(data)
}

func (a Archive) Read(ctx context.Context, input application.ImportInput, accept func(application.ImportRow)) (int, error) {
	if int64(len(input.Archive)) > a.limits.ArchiveBytes {
		return 0, application.ErrLimit
	}
	data, err := a.archiveCSV(ctx, input.Archive, input.Format)
	if err != nil {
		return 0, err
	}
	reader := csv.NewReader(contextReader{ctx, bytes.NewReader(data)})
	fields, err := reader.Read()
	if err != nil || !slices.Equal(fields, header()) {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, application.ErrCSV
	}
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		fields, err = reader.Read()
		if err == io.EOF {
			return total, nil
		}
		if err != nil && !errors.Is(err, csv.ErrFieldCount) {
			return 0, fmt.Errorf("%w: %w", application.ErrCSV, err)
		}
		total++
		if total > a.limits.Records {
			return 0, application.ErrLimit
		}
		if err == nil {
			accept(application.ImportRow{ProductID: fields[0], Name: fields[1], Category: fields[2], Price: fields[3], Created: fields[4]})
		}
	}
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, application.ErrLimit
	}
	return data, nil
}

func (a Archive) archiveCSV(ctx context.Context, archive []byte, kind application.ArchiveFormat) ([]byte, error) {
	var (
		data []byte
		err  error
	)
	switch kind {
	case application.ZIP:
		data, err = a.zipCSV(ctx, archive)
	case application.TAR:
		data, err = a.tarCSV(ctx, archive)
	default:
		return nil, application.ErrArchiveType
	}
	switch {
	case errors.Is(err, application.ErrLimit):
		return nil, application.ErrLimit
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		return nil, fmt.Errorf("%w: %w", application.ErrArchive, err)
	case data == nil:
		return nil, application.ErrArchive
	default:
		return data, nil
	}
}

func (a Archive) zipCSV(ctx context.Context, archive []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	if len(zr.File) > a.limits.Entries {
		return nil, application.ErrLimit
	}
	var selected *zip.File
	remaining := uint64(a.limits.ExpandedBytes)
	for _, entry := range zr.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !safeArchivePath(entry.Name) {
			return nil, application.ErrArchive
		}
		if entry.UncompressedSize64 > remaining {
			return nil, application.ErrLimit
		}
		remaining -= entry.UncompressedSize64
		mode := entry.Mode()
		if mode.IsDir() {
			continue
		}
		if !mode.IsRegular() {
			return nil, application.ErrArchive
		}
		if isCSVEntry(entry.Name) {
			if selected != nil {
				return nil, application.ErrArchive
			}
			selected = entry
		}
	}
	if selected == nil {
		return nil, application.ErrArchive
	}
	reader, err := selected.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return readBounded(contextReader{ctx, reader}, a.limits.ExpandedBytes)
}

func (a Archive) tarCSV(ctx context.Context, archive []byte) ([]byte, error) {
	tr := tar.NewReader(contextReader{ctx, bytes.NewReader(archive)})
	remaining := a.limits.ExpandedBytes
	var selected []byte
	for count := 0; ; count++ {
		entry, err := tr.Next()
		if err == io.EOF {
			return selected, nil
		}
		if err != nil {
			return nil, err
		}
		if count >= a.limits.Entries || entry.Size > remaining {
			return nil, application.ErrLimit
		}
		remaining -= entry.Size
		if !safeArchivePath(entry.Name) {
			return nil, application.ErrArchive
		}
		switch entry.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return nil, application.ErrArchive
		}
		if isCSVEntry(entry.Name) {
			if selected != nil {
				return nil, application.ErrArchive
			}
			selected, err = readBounded(tr, a.limits.ExpandedBytes)
			if err != nil {
				return nil, err
			}
		}
	}
}

func safeArchivePath(name string) bool {
	return name != "" && !path.IsAbs(name) && !strings.ContainsAny(name, "\\:\x00") &&
		!slices.Contains(strings.Split(name, "/"), "..")
}

func isCSVEntry(name string) bool {
	return path.Base(name) == "data.csv" || path.Clean(name) == "test_data.csv"
}

func (a Archive) OpenExport(w io.Writer) (application.ExportWriter, error) {
	zw := zip.NewWriter(w)
	entry, err := zw.Create("data.csv")
	if err != nil {
		return nil, err
	}
	writer := csv.NewWriter(entry)
	if err := writer.Write(header()); err != nil {
		return nil, err
	}
	return &exportWriter{csv: writer, zip: zw}, nil
}

type exportWriter struct {
	csv *csv.Writer
	zip *zip.Writer
}

func (w *exportWriter) WriteRow(row application.ExportRow) error {
	return w.csv.Write([]string{
		strconv.FormatInt(row.ProductID, 10), row.Name, row.Category, row.Price, row.Created,
	})
}

func (w *exportWriter) Finish() error {
	w.csv.Flush()
	if err := w.csv.Error(); err != nil {
		return err
	}
	return w.zip.Close()
}
