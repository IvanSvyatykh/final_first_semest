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
	maxLabelBytes = 256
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

// PriceRecord is populated by NewPriceRecord after checking all input fields.
type PriceRecord struct {
	ProductID int64
	Name      string
	Category  string
	Price     Price
	Created   string
}

type DuplicateKey struct {
	name, category, price string
}

// DuplicateKey uses numeric price equality and preserves case and spaces in labels.
func (r PriceRecord) DuplicateKey() DuplicateKey {
	return DuplicateKey{name: r.Name, category: r.Category, price: r.Price.normalized()}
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
	if !validDate(created) {
		return PriceRecord{}, ErrDate
	}
	return PriceRecord{
		ProductID: number,
		Name:      name,
		Category:  category,
		Price:     Price{text: price},
		Created:   created,
	}, nil
}

func validLabel(value string) bool {
	return len(value) <= maxLabelBytes && strings.TrimSpace(value) != "" &&
		utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func validDate(value string) bool {
	date, err := time.Parse(dateLayout, value)
	return err == nil && date.Year() >= 1 && date.Format(dateLayout) == value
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
	Start string
	End   string
	Min   int64
	Max   int64
}

func NewFilters(start, end, min, max string) (Filters, error) {
	if (start != "" && !validDate(start)) || (end != "" && !validDate(end)) {
		return Filters{}, ErrDate
	}

	filters := Filters{Start: start, End: end}
	var err error
	if min != "" {
		filters.Min, err = positiveInteger(min)
		if err != nil {
			return Filters{}, err
		}
	}
	if max != "" {
		filters.Max, err = positiveInteger(max)
		if err != nil {
			return Filters{}, err
		}
	}
	if end != "" && start > end {
		return Filters{}, ErrDateRange
	}
	if filters.Max != 0 && filters.Min > filters.Max {
		return Filters{}, ErrPriceRange
	}
	return filters, nil
}
