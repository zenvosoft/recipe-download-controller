package domain

import (
	"encoding/csv"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"zenvosoft.com/recipe-download-controller/internal/platform/fault"
)

// number reads a plain decimal number. The words that ParseFloat also takes,
// such as "inf" or "0x1p4", are not settings.
func number(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.Trim(s, "0123456789+-.eE") != "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && !math.IsInf(v, 0) && !math.IsNaN(v)
}

func onOff(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "on", "true", "yes":
		return "1", true
	case "0", "off", "false", "no":
		return "0", true
	}
	return "", false
}

// Clean checks a wanted value against the parameter and returns the stored
// form, or says what is wrong.
func (p Param) Clean(raw string) (value, problem string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", p.Tag + " has no value."
	}
	switch p.Kind {
	case Switch:
		if v, ok := onOff(raw); ok {
			return v, ""
		}
		return "", p.Tag + " must be on or off."
	case Text:
		if utf8.RuneCountInString(raw) > 60 {
			return "", p.Tag + " may have 60 characters."
		}
		return raw, ""
	}
	v, ok := number(raw)
	if !ok {
		return "", p.Tag + " must be a number."
	}
	if v < p.Min || v > p.Max {
		return "", fmt.Sprintf("%s %s is outside the limits %s.", p.Tag, trim(v), strings.TrimSpace(p.Limits()+" "+p.Unit))
	}
	if math.Abs(round(v, p.Decimals)-v) > 1e-9*math.Max(1, math.Abs(v)) {
		return "", fmt.Sprintf("%s takes %d decimals at most.", p.Tag, p.Decimals)
	}
	return trim(v), ""
}

// readActual brings a value from a machine into the stored form. Limits do not
// matter here: the point is to see what the machine has.
func (l Line) readActual(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	switch l.Kind {
	case Switch:
		if v, ok := onOff(raw); ok {
			return v, nil
		}
		return "", fault.Invalid("", "%s must be on or off, not %q.", l.Tag, raw)
	case Text:
		if utf8.RuneCountInString(raw) > 200 {
			return "", fault.Invalid("", "The value of %s is too long.", l.Tag)
		}
		return raw, nil
	}
	v, ok := number(raw)
	if !ok {
		return "", fault.Invalid("", "%s must be a number, not %q.", l.Tag, raw)
	}
	return trim(v), nil
}

// matches compares a value from the machine with the target:
// |actual rounded to the decimals - target| <= tolerance.
func (l Line) matches(actual string) bool {
	if l.Kind != Number {
		return actual == l.Target
	}
	a, ok1 := number(actual)
	t, ok2 := number(l.Target)
	return ok1 && ok2 && math.Abs(round(a, l.Decimals)-t) <= l.Tolerance+1e-9
}

// Pair is one line of a settings file.
type Pair struct{ Tag, Value string }

// ParsePairs reads "tag,value" lines. With semicolons as separator a decimal
// comma is understood. A heading line, empty lines and further columns are
// ignored.
func ParsePairs(data []byte) ([]Pair, error) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	if strings.TrimSpace(text) == "" {
		return nil, fault.Invalid("file", "Choose a file or paste lines with tag and value.")
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return nil, fault.Invalid("file", "The file must be text in UTF-8, for example CSV.")
	}
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	semicolon := strings.Contains(first, ";")
	if semicolon {
		r.Comma = ';'
	}
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fault.Invalid("file", "The file could not be read: %v", err)
	}
	var out []Pair
	seen := map[string]bool{}
	for i, row := range rows {
		if len(row) < 2 {
			return nil, fault.Invalid("file", "Line %d needs a tag and a value.", i+1)
		}
		tag, value := strings.TrimSpace(row[0]), strings.TrimSpace(row[1])
		if i == 0 && same(tag, "tag") {
			continue
		}
		if semicolon && strings.Count(value, ",") == 1 && !strings.Contains(value, ".") {
			if dotted := strings.Replace(value, ",", ".", 1); func() bool { _, ok := number(dotted); return ok }() {
				value = dotted
			}
		}
		key := strings.ToLower(tag)
		if seen[key] {
			return nil, fault.Invalid("file", "The tag %s is in the file twice.", tag)
		}
		seen[key] = true
		out = append(out, Pair{tag, value})
	}
	if len(out) == 0 {
		return nil, fault.Invalid("file", "The file has no values.")
	}
	return out, nil
}
