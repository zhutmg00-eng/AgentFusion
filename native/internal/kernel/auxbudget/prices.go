package auxbudget

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
)

// DecodePrices is the settings boundary. Never interpret a missing, repeated,
// null, string, or underflowed field as a confirmed zero-price token class.
// Direct struct literals are only for callers that validated both fields.
func DecodePrices(raw []byte) (*Prices, error) {
	var p Prices
	if e := json.Unmarshal(raw, &p); e != nil {
		return nil, e
	}
	return &p, nil
}
func (p *Prices) UnmarshalJSON(raw []byte) error {
	if len(raw) > 8192 {
		return errors.New("price_unknown")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	t, e := dec.Token()
	if e != nil || t != json.Delim('{') {
		return errors.New("price_unknown")
	}
	var x Prices
	seen := map[string]bool{}
	for dec.More() {
		key, e := dec.Token()
		if e != nil {
			return errors.New("price_unknown")
		}
		name, ok := key.(string)
		if !ok || seen[name] {
			return errors.New("price_unknown")
		}
		seen[name] = true
		var dst *float64
		switch name {
		case "inputPerMillion":
			dst = &x.InputPerMillion
		case "outputPerMillion":
			dst = &x.OutputPerMillion
		default:
			return errors.New("unknown_price_field")
		}
		val, e := dec.Token()
		num, ok := val.(json.Number)
		if e != nil || !ok {
			return errors.New("price_unknown")
		}
		n, e := strconv.ParseFloat(string(num), 64)
		if e != nil {
			return errors.New("price_unknown")
		}
		mant := strings.FieldsFunc(string(num), func(r rune) bool { return r == 'e' || r == 'E' })[0]
		if n == 0 && strings.ContainsAny(mant, "123456789") {
			return errors.New("price_underflow")
		}
		if _, e = scaled(n, 1000000, true); e != nil {
			return e
		}
		*dst = n
	}
	if t, e = dec.Token(); e != nil || t != json.Delim('}') || len(seen) != 2 {
		return errors.New("price_unknown")
	}
	if _, e = dec.Token(); e != io.EOF {
		return errors.New("trailing_price_data")
	}
	*p = x
	return nil
}
