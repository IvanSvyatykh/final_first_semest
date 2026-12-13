package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	_ "github.com/lib/pq"

	"project_sem/internal/application"
	"project_sem/internal/domain"
)

const createPrices = `
CREATE TABLE IF NOT EXISTS prices (
    id BIGINT NOT NULL CHECK (id > 0),
    name TEXT COLLATE "C" NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 256),
    category TEXT COLLATE "C" NOT NULL CHECK (octet_length(category) BETWEEN 1 AND 256),
    price NUMERIC NOT NULL CHECK (price > 0 AND price < 10000000000000000 AND scale(price) <= 2),
    create_date DATE NOT NULL CHECK (create_date BETWEEN DATE '0001-01-01' AND DATE '9999-12-31'),
    PRIMARY KEY (name, category, price)
)`

type Prices struct{ db *sql.DB }

func NewPrices(db *sql.DB) Prices { return Prices{db: db} }

func (s Prices) Initialize(ctx context.Context) error {
	if err := s.initialize(ctx); err != nil {
		return fmt.Errorf("initialize prices table: %w", err)
	}
	return nil
}

func (s Prices) initialize(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockImports(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, createPrices); err != nil {
		return err
	}
	return tx.Commit()
}

func lockImports(ctx context.Context, tx *sql.Tx) error {
	// This lock orders imports and also protects initialization by concurrent instances.
	const importLockID = 4161134080
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", int64(importLockID))
	return err
}

func (s Prices) Save(ctx context.Context, records []domain.PriceRecord) (application.SavedPrices, error) {
	stats, err := s.save(ctx, records)
	if err != nil {
		return application.SavedPrices{}, fmt.Errorf("save price records: %w", err)
	}
	return stats, nil
}

func (s Prices) save(ctx context.Context, records []domain.PriceRecord) (application.SavedPrices, error) {
	var stats application.SavedPrices
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()
	if err := lockImports(ctx, tx); err != nil {
		return stats, err
	}

	const batchSize = 500
	for len(records) > 0 {
		n := min(batchSize, len(records))
		inserted, err := insertPrices(ctx, tx, records[:n])
		if err != nil {
			return stats, err
		}
		stats.Inserted += inserted
		records = records[n:]
	}

	err = tx.QueryRowContext(ctx, `
        SELECT COUNT(DISTINCT category), COALESCE(SUM(price), 0)::text FROM prices
    `).Scan(&stats.Categories, &stats.TotalPrice)
	if err != nil {
		return stats, err
	}
	return stats, tx.Commit()
}

func insertPrices(ctx context.Context, tx *sql.Tx, records []domain.PriceRecord) (int64, error) {
	var query strings.Builder
	query.WriteString("INSERT INTO prices (id, name, category, price, create_date) VALUES ")
	args := make([]any, 0, len(records)*5)
	for i, record := range records {
		if i > 0 {
			query.WriteByte(',')
		}
		base := len(args)
		fmt.Fprintf(&query, "($%d,$%d,$%d,$%d,$%d)", base+1, base+2, base+3, base+4, base+5)
		args = append(args, record.ProductID().Int64(), record.Name(), record.Category(), record.Price().String(), record.Created().String())
	}
	query.WriteString(" ON CONFLICT (name, category, price) DO NOTHING")
	result, err := tx.ExecContext(ctx, query.String(), args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s Prices) Visit(ctx context.Context, filters domain.Filters, emit func(application.ExportRow) error) error {
	if err := s.visit(ctx, filters, emit); err != nil {
		return fmt.Errorf("read price records: %w", err)
	}
	return nil
}

func (s Prices) visit(ctx context.Context, filters domain.Filters, emit func(application.ExportRow) error) error {
	var query strings.Builder
	query.WriteString(`SELECT id, name, category, price::text, to_char(create_date, 'YYYY-MM-DD') FROM prices WHERE TRUE`)
	args := make([]any, 0, 4)
	for _, bound := range []struct {
		expression string
		value      any
		provided   bool
	}{
		{"create_date >=", filters.Start().String(), filters.Start().String() != ""},
		{"create_date <=", filters.End().String(), filters.End().String() != ""},
		{"price >=", filters.Min(), filters.Min() != 0},
		{"price <=", filters.Max(), filters.Max() != 0},
	} {
		if bound.provided {
			args = append(args, bound.value)
			fmt.Fprintf(&query, " AND %s $%d", bound.expression, len(args))
		}
	}
	query.WriteString(" ORDER BY id, create_date, name, category, price")
	rows, err := s.db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var record application.ExportRow
		if err := rows.Scan(&record.ProductID, &record.Name, &record.Category, &record.Price, &record.Created); err != nil {
			return err
		}
		if err := emit(record); err != nil {
			return err
		}
	}
	return rows.Err()
}
