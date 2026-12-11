package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// ParamRule is a rule that takes values from rules.<id>.params in the config
// file: class-to-issuer mappings, internal host patterns, allowlists. Those
// values belong in the user's private config, not in the rule.
type ParamRule interface {
	Rule
	// Params returns a pointer to a new zero value of the rule's params
	// struct. The engine decodes the config into it strictly, so a
	// misspelled key is an error that names the rule.
	Params() any
	// WithParams returns the rule set up with p, which is the value Params
	// returned after decoding, or nil when the config gives no params. A rule
	// that cannot run without params returns ErrParamsRequired for nil. The
	// returned rule must keep the same ID.
	WithParams(p any) (Rule, error)
	// ParamsExample is the YAML that goes under params, shown by
	// `k8s-doctor rules`.
	ParamsExample() string
}

// ErrParamsRequired is returned by ParamRule.WithParams(nil) when the rule
// cannot run without params. The engine then lists the rule as not run.
var ErrParamsRequired = errors.New("needs params")

// ParamField describes one field of a params struct.
type ParamField struct {
	Name        string
	Type        string
	Description string
}

// ParamFields lists the fields of a ParamRule's params struct, from their
// json names and `doc` struct tags, in declaration order.
func ParamFields(r ParamRule) []ParamField {
	t := reflect.TypeOf(r.Params())
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	var out []ParamField
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, ParamField{Name: name, Type: typeName(f.Type), Description: f.Tag.Get("doc")})
	}
	return out
}

// typeName spells a params field type the way a YAML author thinks of it.
func typeName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return typeName(t.Elem())
	case reflect.Slice, reflect.Array:
		return "list of " + typeName(t.Elem())
	case reflect.Map:
		return "map of " + typeName(t.Key()) + " to " + typeName(t.Elem())
	case reflect.Struct:
		return "object"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Bool:
		return "boolean"
	default:
		return t.Kind().String()
	}
}

// configure sets a rule up with its raw params. raw is JSON, as the config
// loader converts YAML to JSON; empty raw or null (a bare "params:") means
// no params were given. A panic in the rule's own code is an error that
// names it, as in the engine's evaluate, so one rule cannot stop the run.
func configure(rule Rule, raw []byte) (configured Rule, err error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		raw = nil
	}
	pr, ok := rule.(ParamRule)
	if !ok {
		if len(raw) > 0 {
			return nil, errors.New("takes no params")
		}
		return rule, nil
	}
	defer func() {
		if r := recover(); r != nil {
			configured, err = nil, fmt.Errorf("params: rule failed: %v", r)
		}
	}()
	var p any
	if len(raw) > 0 {
		p = pr.Params()
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(p); err != nil {
			return nil, fmt.Errorf("params: %w", paramsError(err))
		}
	}
	configured, err = pr.WithParams(p)
	if err != nil {
		return nil, err
	}
	if configured == nil || configured.ID() != rule.ID() {
		return nil, errors.New("configured rule has a different id")
	}
	return configured, nil
}

// paramsError rewrites encoding/json errors into config terms: the key
// that is wrong, not the Go type it was decoded into.
func paramsError(err error) error {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		if te.Field == "" {
			return fmt.Errorf("must be %s, not %s", jsonKind(te.Type), te.Value)
		}
		return fmt.Errorf("%s: must be %s, not %s", te.Field, jsonKind(te.Type), te.Value)
	}
	msg := err.Error()
	if field, ok := strings.CutPrefix(msg, "json: unknown field "); ok {
		return fmt.Errorf("unknown key %s", field)
	}
	return err
}

func jsonKind(t reflect.Type) string {
	n := typeName(t)
	if strings.ContainsAny(n[:1], "aeiou") {
		return "an " + n
	}
	return "a " + n
}
