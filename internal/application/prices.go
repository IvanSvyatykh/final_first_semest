package application

import (
	"context"
	"errors"
	"fmt"
	"io"

	"project_sem/internal/domain"
)

var (
	ErrArchive     = errors.New("invalid archive or missing or ambiguous CSV")
	ErrCSV         = errors.New("invalid CSV structure")
	ErrLimit       = errors.New("import size limit exceeded")
	ErrArchiveType = errors.New("type must be zip or tar")
	ErrFilters     = errors.New("invalid filters")
	ErrStorage     = errors.New("prices storage failed")
	ErrExport      = errors.New("could not export prices")
)

type ArchiveFormat string

const (
	ZIP ArchiveFormat = "zip"
	TAR ArchiveFormat = "tar"
)

func ParseArchiveFormat(value string) (ArchiveFormat, error) {
	switch ArchiveFormat(value) {
	case ZIP, TAR:
		return ArchiveFormat(value), nil
	default:
		return "", ErrArchiveType
	}
}

type ImportInput struct {
	Archive []byte
	Format  ArchiveFormat
}

type ImportRow struct {
	ProductID, Name, Category, Price, Created string
}

type ImportResult struct {
	TotalCount      int
	DuplicatesCount int64
	TotalItems      int64
	TotalCategories int64
	TotalPrice      string
}

type SavedPrices struct {
	Inserted, Categories int64
	TotalPrice           string
}

type ImportSource interface {
	Read(context.Context, ImportInput, func(ImportRow)) (int, error)
}

type ImportRepository interface {
	Save(context.Context, []domain.PriceRecord) (SavedPrices, error)
}

type ImportPrices struct {
	source     ImportSource
	repository ImportRepository
}

func NewImportPrices(source ImportSource, repository ImportRepository) ImportPrices {
	return ImportPrices{source: source, repository: repository}
}

func (useCase ImportPrices) Execute(ctx context.Context, input ImportInput) (ImportResult, error) {
	var records []domain.PriceRecord
	seen := make(map[domain.DuplicateKey]struct{})
	var duplicates int64
	total, err := useCase.source.Read(ctx, input, func(row ImportRow) {
		record, err := domain.NewPriceRecord(row.ProductID, row.Name, row.Category, row.Price, row.Created)
		if err != nil {
			return
		}
		key := record.DuplicateKey()
		if _, exists := seen[key]; exists {
			duplicates++
			return
		}
		seen[key] = struct{}{}
		records = append(records, record)
	})
	if err != nil {
		return ImportResult{}, err
	}

	result, err := useCase.repository.Save(ctx, records)
	if err != nil {
		return ImportResult{}, fmt.Errorf("%w: %w", ErrStorage, err)
	}
	return ImportResult{
		TotalCount:      total,
		DuplicatesCount: duplicates + int64(len(records)) - result.Inserted,
		TotalItems:      result.Inserted,
		TotalCategories: result.Categories,
		TotalPrice:      result.TotalPrice,
	}, nil
}

type ExportInput struct{ filters domain.Filters }

func NewExportInput(start, end, min, max string) (ExportInput, error) {
	filters, err := domain.NewFilters(start, end, min, max)
	if err != nil {
		return ExportInput{}, fmt.Errorf("%w: %w", ErrFilters, err)
	}
	return ExportInput{filters: filters}, nil
}

type ExportRow struct {
	ProductID                      int64
	Name, Category, Price, Created string
}

type ExportRepository interface {
	Visit(context.Context, domain.Filters, func(ExportRow) error) error
}

type ExportDestination interface {
	OpenExport(io.Writer) (ExportWriter, error)
}

type ExportWriter interface {
	WriteRow(ExportRow) error
	Finish() error
}

type ExportPrices struct {
	repository  ExportRepository
	destination ExportDestination
}

func NewExportPrices(repository ExportRepository, destination ExportDestination) ExportPrices {
	return ExportPrices{repository: repository, destination: destination}
}

func (useCase ExportPrices) Execute(ctx context.Context, input ExportInput, output io.Writer) error {
	writer, err := useCase.destination.OpenExport(output)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrExport, err)
	}
	if err := useCase.repository.Visit(ctx, input.filters, writer.WriteRow); err != nil {
		return fmt.Errorf("%w: %w", ErrExport, err)
	}
	if err := writer.Finish(); err != nil {
		return fmt.Errorf("%w: %w", ErrExport, err)
	}
	return nil
}
