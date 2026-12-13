package domain

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	dateLayout    = "2006-01-02"
	MaxLabelBytes = 256
)

var (
	ErrProductID       = errors.New("invalid product ID")
	ErrName            = errors.New("invalid product name")
	ErrCategory        = errors.New("invalid price category")
	ErrPrice           = errors.New("invalid price")
	ErrDate            = errors.New("provide one YYYY-MM-DD value per date filter")
	ErrPriceBound      = errors.New("provide one positive integer per price filter")
	ErrPriceBoundRange = errors.New("price filter is out of range")
	ErrDateRange       = errors.New("start must be on or before end")
	ErrPriceRange      = errors.New("min must be less than or equal to max")

	digits  = regexp.MustCompile(`^[0-9]+$`)
	decimal = regexp.MustCompile(`^[0-9]{1,16}(\.[0-9]{1,2})?$`)
)

type ProductID struct{ value int64 }

func (id ProductID) Int64() int64 { return id.value }

type Price struct{ text string }

// String preserves the input's decimal scale for persistence and export.
func (price Price) String() string { return price.text }

func (price Price) normalized() string {
	whole, fraction, _ := strings.Cut(price.text, ".")
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	fraction = strings.TrimRight(fraction, "0")
	if fraction == "" {
		return whole
	}
	return whole + "." + fraction
}

type Date struct{ text string }

func (date Date) String() string { return date.text }

type PriceRecord struct {
	id             ProductID
	name, category string
	price          Price
	created        Date
}

func (r PriceRecord) ProductID() ProductID { return r.id }
func (r PriceRecord) Name() string         { return r.name }
func (r PriceRecord) Category() string     { return r.category }
func (r PriceRecord) Price() Price         { return r.price }
func (r PriceRecord) Created() Date        { return r.created }

type DuplicateKey struct {
	name, category, price string
}

// DuplicateKey uses numeric price equality and preserves case and spaces in labels.
func (r PriceRecord) DuplicateKey() DuplicateKey {
	return DuplicateKey{r.name, r.category, r.price.normalized()}
}

func NewPriceRecord(id, name, category, price, created string) (PriceRecord, error) {
	number, err := positiveInteger(id)
	if err != nil {
		return PriceRecord{}, ErrProductID
	}
	if !validLabel(name) {
		return PriceRecord{}, ErrName
	}
	if !validLabel(category) {
		return PriceRecord{}, ErrCategory
	}
	if !decimal.MatchString(price) || strings.Trim(price, "0.") == "" {
		return PriceRecord{}, ErrPrice
	}
	date, err := parseDate(created)
	if err != nil {
		return PriceRecord{}, err
	}
	return PriceRecord{ProductID{number}, name, category, Price{price}, date}, nil
}

func validLabel(value string) bool {
	return len(value) <= MaxLabelBytes && strings.TrimSpace(value) != "" &&
		utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func parseDate(value string) (Date, error) {
	date, err := time.Parse(dateLayout, value)
	if err != nil || date.Year() < 1 || date.Format(dateLayout) != value {
		return Date{}, ErrDate
	}
	return Date{value}, nil
}

func positiveInteger(value string) (int64, error) {
	if !digits.MatchString(value) {
		return 0, ErrPriceBound
	}
	result, err := strconv.ParseInt(value, 10, 64)
	if err != nil || result < 1 {
		return 0, ErrPriceBoundRange
	}
	return result, nil
}

type Filters struct {
	start, end Date
	min, max   int64
}

func (f Filters) Start() Date { return f.start }
func (f Filters) End() Date   { return f.end }
func (f Filters) Min() int64  { return f.min }
func (f Filters) Max() int64  { return f.max }

func NewFilters(start, end, min, max string) (Filters, error) {
	var filters Filters
	for _, bound := range []struct {
		value string
		date  *Date
	}{{start, &filters.start}, {end, &filters.end}} {
		if bound.value != "" {
			date, err := parseDate(bound.value)
			if err != nil {
				return Filters{}, err
			}
			*bound.date = date
		}
	}
	for _, bound := range []struct {
		value string
		price *int64
	}{{min, &filters.min}, {max, &filters.max}} {
		if bound.value != "" {
			price, err := positiveInteger(bound.value)
			if err != nil {
				return Filters{}, err
			}
			*bound.price = price
		}
	}
	if end != "" && start > end {
		return Filters{}, ErrDateRange
	}
	if filters.max != 0 && filters.min > filters.max {
		return Filters{}, ErrPriceRange
	}
	return filters, nil
}
