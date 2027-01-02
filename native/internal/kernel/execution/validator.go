package execution

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Validator implements only the local kernel's transcribed JSON-schema subset.
// Unknown keywords/dialects and unsupported regex constructs fail closed at
// registration; no reference resolver or network loader exists.
type Validator struct{ root *rule }
type rule struct {
	always                                 *bool
	types                                  []string
	required                               []string
	props                                  map[string]*rule
	items, extra                           *rule
	choices                                []*rule
	enumerated                             []any
	constant                               any
	hasConst                               bool
	min, max, exclusiveMin, exclusiveMax   *float64
	minChars, maxChars, minItems, maxItems *int
	nonspace                               bool
}

func freeze(v any) (any, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	if len(b) > 32<<20 {
		return nil, errors.New("value exceeds local JSON budget")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var clone any
	e = d.Decode(&clone)
	return clone, e
}
func same(a, b any) bool {
	switch x := a.(type) {
	case json.Number:
		f, e := x.Float64()
		g, ok := num(b)
		return e == nil && ok && f == g
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i, v := range x {
			if !same(v, y[i]) {
				return false
			}
		}
		return true
	case M:
		y, ok := b.(M)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !same(v, w) {
				return false
			}
		}
		return true
	}
	return reflectScalar(a, b)
}
func reflectScalar(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	}
	return false
}
func num(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case json.Number:
		f, e := x.Float64()
		return f, e == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}
func exactNum(n json.Number) bool {
	str := string(n)
	if len(str) > 96 {
		return false
	}
	v, ok := num(n)
	if !ok || (math.Trunc(v) == v && math.Abs(v) > 9007199254740991) {
		return false
	}
	if i := strings.IndexAny(str, "eE"); i >= 0 {
		exp, e := strconv.Atoi(str[i+1:])
		if e != nil || exp < -400 || exp > 400 {
			return false
		}
	}
	a, ok := new(big.Rat).SetString(str)
	if !ok {
		return false
	}
	b, ok := new(big.Rat).SetString(strconv.FormatFloat(v, 'g', -1, 64))
	return ok && a.Cmp(b) == 0
}
func lossless(v any) bool {
	switch x := v.(type) {
	case json.Number:
		return exactNum(x)
	case []any:
		for _, v := range x {
			if !lossless(v) {
				return false
			}
		}
	case M:
		for _, v := range x {
			if !lossless(v) {
				return false
			}
		}
	}
	return true
}
func schemaError(why string) error { return errors.New("unsupported or invalid schema: " + why) }
func CompileSchema(o M) (*Validator, error) {
	if o == nil {
		return nil, schemaError("missing schema")
	}
	v, e := freeze(o)
	if e != nil {
		return nil, e
	}
	r, e := compile(v, 0)
	if e != nil {
		return nil, e
	}
	return &Validator{r}, nil
}
func nameList(v any) ([]string, error) {
	a, ok := v.([]any)
	if !ok {
		return nil, schemaError("expected string array")
	}
	seen := map[string]bool{}
	var out []string
	for _, v := range a {
		s, ok := v.(string)
		if !ok || seen[s] {
			return nil, schemaError("invalid list item")
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, nil
}
func compile(v any, depth int) (*rule, error) {
	if depth > 32 {
		return nil, schemaError("depth")
	}
	r := new(rule)
	if b, ok := v.(bool); ok {
		r.always = &b
		return r, nil
	}
	o, ok := v.(M)
	if !ok {
		return nil, schemaError("not an object")
	}
	for k, value := range o {
		var e error
		switch k {
		case "$schema":
			switch value {
			case "http://json-schema.org/draft-07/schema#", "https://json-schema.org/draft/2019-09/schema", "https://json-schema.org/draft/2020-12/schema":
			default:
				return nil, schemaError("dialect")
			}
		case "title", "description", "$comment", "$id", "format":
			if _, ok := value.(string); !ok {
				return nil, schemaError(k)
			}
		case "default", "examples", "readOnly", "writeOnly", "deprecated": // Annotations, not permission grants.
		case "type":
			if s, ok := value.(string); ok {
				r.types = []string{s}
			} else {
				r.types, e = nameList(value)
			}
			if len(r.types) == 0 {
				return nil, schemaError("empty types")
			}
			for _, t := range r.types {
				switch t {
				case "object", "array", "number", "integer", "string", "boolean", "null":
				default:
					return nil, schemaError("type")
				}
			}
		case "properties":
			p, ok := value.(M)
			if !ok {
				return nil, schemaError(k)
			}
			r.props = map[string]*rule{}
			for name, v := range p {
				r.props[name], e = compile(v, depth+1)
				if e != nil {
					return nil, e
				}
			}
		case "required":
			r.required, e = nameList(value)
		case "items":
			r.items, e = compile(value, depth+1)
		case "additionalProperties":
			r.extra, e = compile(value, depth+1)
		case "anyOf":
			a, ok := value.([]any)
			if !ok || len(a) == 0 || len(a) > 64 {
				return nil, schemaError(k)
			}
			for _, v := range a {
				c, e := compile(v, depth+1)
				if e != nil {
					return nil, e
				}
				r.choices = append(r.choices, c)
			}
		case "enum":
			a, ok := value.([]any)
			if !ok || len(a) == 0 || !lossless(a) {
				return nil, schemaError(k)
			}
			r.enumerated = a
		case "const":
			if !lossless(value) {
				return nil, schemaError(k)
			}
			r.hasConst = true
			r.constant = value
		case "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum":
			n, ok := num(value)
			if !ok || !lossless(value) {
				return nil, schemaError(k)
			}
			switch k {
			case "minimum":
				r.min = &n
			case "maximum":
				r.max = &n
			case "exclusiveMinimum":
				r.exclusiveMin = &n
			case "exclusiveMaximum":
				r.exclusiveMax = &n
			}
		case "minLength", "maxLength", "minItems", "maxItems":
			n, ok := num(value)
			if !ok || math.Trunc(n) != n || n < 0 || n > 1<<30 {
				return nil, schemaError(k)
			}
			i := int(n)
			switch k {
			case "minLength":
				r.minChars = &i
			case "maxLength":
				r.maxChars = &i
			case "minItems":
				r.minItems = &i
			case "maxItems":
				r.maxItems = &i
			}
		case "pattern":
			s, ok := value.(string)
			if !ok {
				return nil, schemaError(k)
			}
			if s == "\\S" {
				r.nonspace = true
			} else {
				return nil, schemaError("nonportable regular expression")
			}
		default:
			return nil, schemaError(k)
		}
		if e != nil {
			return nil, e
		}
	}
	return r, nil
}
func (r *rule) isType(v any) bool {
	if len(r.types) == 0 {
		return true
	}
	for _, typ := range r.types {
		switch typ {
		case "object":
			if _, ok := v.(M); ok {
				return true
			}
		case "array":
			if _, ok := v.([]any); ok {
				return true
			}
		case "boolean":
			if _, ok := v.(bool); ok {
				return true
			}
		case "string":
			if _, ok := v.(string); ok {
				return true
			}
		case "null":
			if v == nil {
				return true
			}
		case "number", "integer":
			if n, ok := num(v); ok && (typ == "number" || math.Trunc(n) == n) {
				return true
			}
		}
	}
	return false
}
func (r *rule) valid(v any) bool {
	if r.always != nil {
		return *r.always
	}
	if !r.isType(v) {
		return false
	}
	if r.hasConst && !same(r.constant, v) {
		return false
	}
	if len(r.enumerated) > 0 {
		found := false
		for _, w := range r.enumerated {
			if same(w, v) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(r.choices) > 0 {
		yes := false
		for _, c := range r.choices {
			if c.valid(v) {
				yes = true
				break
			}
		}
		if !yes {
			return false
		}
	}
	switch x := v.(type) {
	case M:
		for _, k := range r.required {
			if _, ok := x[k]; !ok {
				return false
			}
		}
		for k, w := range x {
			p := r.props[k]
			if p == nil {
				p = r.extra
			}
			if p != nil && !p.valid(w) {
				return false
			}
		}
	case []any:
		l := len(x)
		if r.minItems != nil && l < *r.minItems || r.maxItems != nil && l > *r.maxItems {
			return false
		}
		if r.items != nil {
			for _, w := range x {
				if !r.items.valid(w) {
					return false
				}
			}
		}
	case string:
		l := utf8.RuneCountInString(x)
		if r.minChars != nil && l < *r.minChars || r.maxChars != nil && l > *r.maxChars || r.nonspace && strings.TrimFunc(x, ecmaWhite) == "" {
			return false
		}
	default:
		if n, ok := num(v); ok && (r.min != nil && n < *r.min || r.max != nil && n > *r.max || r.exclusiveMin != nil && n <= *r.exclusiveMin || r.exclusiveMax != nil && n >= *r.exclusiveMax) {
			return false
		}
	}
	return true
}

var sensitiveKey = regexp.MustCompile("(?i)path|file|directory|^cwd$|target|dest|source|command|content|^(old|new)?text$|delete|remove|overwrite|force|recursive|confirm|approval|dry_?run")
var decimal = regexp.MustCompile("^-?(0|[1-9]\\d*)(\\.\\d+)?$")

func (r *rule) repair(v any, key string) (any, error) {
	if len(r.types) != 1 || sensitiveKey.MatchString(key) {
		return v, nil
	}
	typ := r.types[0]
	if input, ok := v.(string); ok {
		raw := strings.TrimSpace(input)
		switch typ {
		case "boolean":
			if raw == "true" || raw == "false" {
				return raw == "true", nil
			}
		case "integer", "number":
			if decimal.MatchString(raw) {
				n := json.Number(raw)
				if !exactNum(n) {
					return nil, errors.New("参数无法无损转换")
				}
				f, _ := n.Float64()
				b, _ := json.Marshal(f)
				if string(b) == raw && (typ == "number" || math.Trunc(f) == f) {
					return n, nil
				}
			}
		case "object", "array":
			if (typ == "object" && strings.HasPrefix(raw, "{")) || (typ == "array" && strings.HasPrefix(raw, "[")) {
				d := json.NewDecoder(strings.NewReader(raw))
				d.UseNumber()
				w, e := strictToken(d, 0)
				if e != nil {
					return nil, errors.New("容器 JSON 无效或包含重复字段")
				}
				if _, e = d.Token(); e != io.EOF {
					return nil, errors.New("容器 JSON 尾部有多余数据")
				}
				if !lossless(w) {
					return nil, errors.New("容器数字无法无损转换")
				}
				v = w
			}
		}
	}
	if a, ok := v.([]any); ok && typ == "array" && r.items != nil {
		for i, w := range a {
			c, e := r.items.repair(w, "")
			if e != nil {
				return nil, e
			}
			a[i] = c
		}
	}
	if m, ok := v.(M); ok && typ == "object" {
		for k, w := range m {
			if c := r.props[k]; c != nil {
				q, e := c.repair(w, k)
				if e != nil {
					return nil, e
				}
				m[k] = q
			}
		}
	}
	return v, nil
}

// Check returns a detached, semantically validated copy. It never repairs
// approval-sensitive fields or silently drops unknown properties.
func ecmaWhite(r rune) bool {
	switch r {
	case 9, 10, 11, 12, 13, 32, 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}
func (v *Validator) Check(args M, repair bool) (M, error) {
	if v == nil || v.root == nil || args == nil {
		return nil, errors.New("参数或 Schema 无效")
	}
	q, e := freeze(args)
	if e != nil || !lossless(q) {
		return nil, errors.New("参数无法无损转换")
	}
	if v.root.valid(q) {
		return q.(M), nil
	}
	if repair {
		q, e = v.root.repair(q, "")
		if e != nil {
			return nil, e
		}
		if v.root.valid(q) {
			return q.(M), nil
		}
	}
	if why := v.root.explain(q); why != "" {
		return nil, fmt.Errorf("参数不符合工具 Schema：%s", why)
	}
	return nil, fmt.Errorf("参数不符合工具 Schema")
}

// explain names the first top-level field that breaks the schema, using only
// field names and the schema's own constraints (never argument values), so
// the model can correct the call instead of guessing.
func (r *rule) explain(v any) string {
	x, ok := v.(M)
	if !ok || r == nil || r.props == nil {
		return ""
	}
	for _, k := range r.required {
		if _, ok := x[k]; !ok {
			return "缺少必填字段 " + k
		}
	}
	keys := make([]string, 0, len(x))
	for k := range x {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := r.props[k]
		if p == nil {
			if r.extra != nil && r.extra.always != nil && !*r.extra.always {
				return "不支持的字段 " + k
			}
			continue
		}
		if p.valid(x[k]) {
			continue
		}
		var want []string
		if len(p.types) > 0 {
			want = append(want, "类型 "+strings.Join(p.types, "/"))
		}
		f := func(n *float64) string { return strconv.FormatFloat(*n, 'f', -1, 64) }
		if p.min != nil && p.max != nil {
			want = append(want, "范围 "+f(p.min)+"–"+f(p.max))
		} else if p.min != nil {
			want = append(want, "≥ "+f(p.min))
		} else if p.max != nil {
			want = append(want, "≤ "+f(p.max))
		}
		if len(p.enumerated) > 0 {
			opts := []string{}
			for _, e := range p.enumerated {
				opts = append(opts, fmt.Sprint(e))
			}
			want = append(want, "可选值 "+strings.Join(opts, "/"))
		}
		if len(want) == 0 {
			return "字段 " + k + " 不符合要求"
		}
		return "字段 " + k + " 须为" + strings.Join(want, "，")
	}
	return ""
}
