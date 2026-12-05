package web

import (
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"unicode/utf8"

	"go.cluion.com/cluvarc/internal/textvalue"
)

type source string

const (
	fromPath   source = "path"
	fromQuery  source = "query"
	fromHeader source = "header"
)

var sources = [...]source{fromPath, fromQuery, fromHeader}

func (s source) label() string {
	if s == fromHeader {
		return "header"
	}
	return string(s) + " parameter"
}

type param struct {
	src   source
	name  string
	index int
}

// binder fills In from a request using field metadata analyzed once at registration.
type binder struct {
	params []param
	query  bool
	body   bool
	// bodyType holds only the body fields when In also has params, so the body cannot name a param field.
	bodyType reflect.Type
	bodyIdx  []int
}

func newBinder(t reflect.Type, method, path string) (*binder, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("input type %s must be a struct", t)
	}
	wild := wildcards(path)
	b := &binder{}
	var bodyFields []reflect.StructField
	for i := range t.NumField() {
		f := t.Field(i)
		src, name, err := paramTag(f)
		if err != nil {
			return nil, err
		}
		if src == "" {
			if f.Anonymous && hasParamTags(f.Type, map[reflect.Type]bool{}) {
				return nil, fmt.Errorf("embedded field %s: path, query and header tags work only on top-level fields", f.Name)
			}
			if (f.IsExported() || f.Anonymous) && f.Tag.Get("json") != "-" {
				bodyFields = append(bodyFields, f)
			}
			continue
		}
		switch {
		case !f.IsExported():
			return nil, fmt.Errorf("field %s: tagged fields must be exported", f.Name)
		case !textvalue.Supported(f.Type):
			return nil, fmt.Errorf("field %s: unsupported type %s for %s", f.Name, f.Type, src)
		case src == fromPath && !wild[name]:
			return nil, fmt.Errorf("field %s: the route has no {%s} wildcard", f.Name, name)
		}
		if src == fromHeader {
			name = http.CanonicalHeaderKey(name)
		}
		b.query = b.query || src == fromQuery
		b.params = append(b.params, param{src: src, name: name, index: i})
	}
	if len(bodyFields) == 0 {
		return b, nil
	}
	if method == http.MethodGet || method == http.MethodHead {
		return nil, fmt.Errorf("field %s: %s handlers cannot read a request body; tag it with path, query or header", bodyFields[0].Name, method)
	}
	b.body = true
	if len(b.params) > 0 {
		fields := make([]reflect.StructField, len(bodyFields))
		for i, f := range bodyFields {
			if f.Anonymous {
				return nil, fmt.Errorf("embedded field %s: not supported when the input also has path, query or header fields", f.Name)
			}
			fields[i] = reflect.StructField{Name: f.Name, Type: f.Type, Tag: f.Tag}
			b.bodyIdx = append(b.bodyIdx, f.Index[0])
		}
		b.bodyType = reflect.StructOf(fields)
	}
	return b, nil
}

func paramTag(f reflect.StructField) (source, string, error) {
	var found source
	var name string
	for _, src := range sources {
		v, ok := f.Tag.Lookup(string(src))
		if !ok {
			continue
		}
		if found != "" {
			return "", "", fmt.Errorf("field %s: use only one of the path, query and header tags", f.Name)
		}
		if v == "" {
			return "", "", fmt.Errorf("field %s: %s tag needs a name", f.Name, src)
		}
		found, name = src, v
	}
	return found, name, nil
}

func hasParamTags(t reflect.Type, seen map[reflect.Type]bool) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return false
	}
	seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		if src, _, err := paramTag(f); src != "" || err != nil {
			return true
		}
		if f.Anonymous && hasParamTags(f.Type, seen) {
			return true
		}
	}
	return false
}

// wildcards returns the wildcard names in a ServeMux path, such as id for {id} and rest for {rest...}.
func wildcards(path string) map[string]bool {
	names := make(map[string]bool)
	for seg := range strings.SplitSeq(path, "/") {
		if len(seg) > 2 && seg[0] == '{' && seg[len(seg)-1] == '}' {
			if name := strings.TrimSuffix(seg[1:len(seg)-1], "..."); name != "$" {
				names[name] = true
			}
		}
	}
	return names
}

func (b *binder) bind(w http.ResponseWriter, r *http.Request, in reflect.Value, cfg *typedConfig) error {
	if b.body {
		if err := b.decode(w, r, in, cfg); err != nil {
			return err
		}
	}
	var query url.Values
	if b.query {
		query = r.URL.Query()
	}
	for _, p := range b.params {
		raw, n := p.lookup(r, query)
		if n == 0 {
			continue
		}
		if n > 1 {
			return NewError(http.StatusBadRequest, fmt.Sprintf("%s %q must not be repeated", p.src.label(), p.name))
		}
		// A JSON body must be valid UTF-8 too, and a bound string may end up in a JSON response.
		if !utf8.ValidString(raw) {
			return NewError(http.StatusBadRequest, fmt.Sprintf("%s %q must be valid UTF-8", p.src.label(), p.name))
		}
		if err := textvalue.Set(in.Field(p.index), raw); err != nil {
			return &Error{Status: http.StatusBadRequest, Detail: fmt.Sprintf("invalid %s %q", p.src.label(), p.name), Err: err}
		}
	}
	return nil
}

// lookup returns the raw value and how many values the request has for p.
func (p param) lookup(r *http.Request, query url.Values) (string, int) {
	var vals []string
	switch p.src {
	case fromPath:
		return r.PathValue(p.name), 1
	case fromQuery:
		vals = query[p.name]
	case fromHeader:
		vals = r.Header[p.name]
	}
	if len(vals) == 0 {
		return "", 0
	}
	return vals[0], len(vals)
}

func (b *binder) decode(w http.ResponseWriter, r *http.Request, in reflect.Value, cfg *typedConfig) error {
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
			return NewError(http.StatusUnsupportedMediaType, "request body must be application/json")
		}
	}
	target := in
	if b.bodyType != nil {
		target = reflect.New(b.bodyType).Elem()
	}
	body := http.MaxBytesReader(w, r.Body, cfg.maxBody)
	if err := json.UnmarshalRead(body, target.Addr().Interface(), json.RejectUnknownMembers(!cfg.allowUnknown)); err != nil {
		return bodyError(err)
	}
	for i, idx := range b.bodyIdx {
		in.Field(idx).Set(target.Field(i))
	}
	return nil
}

func bodyError(err error) error {
	var tooLarge *http.MaxBytesError
	var semantic *json.SemanticError
	detail := "request body is not valid JSON"
	switch {
	case errors.As(err, &tooLarge):
		return &Error{Status: http.StatusRequestEntityTooLarge, Detail: "request body is too large", Err: err}
	case errors.Is(err, io.ErrUnexpectedEOF):
		detail = "request body is empty or incomplete"
	case errors.As(err, &semantic) && semantic.JSONPointer == "":
		detail = "request body must be a JSON object"
	case errors.As(err, &semantic):
		field := strings.ReplaceAll(strings.TrimPrefix(string(semantic.JSONPointer), "/"), "/", ".")
		detail = fmt.Sprintf("field %q has the wrong type", field)
		if errors.Is(err, json.ErrUnknownName) {
			detail = fmt.Sprintf("unknown field %q", field)
		}
	}
	return &Error{Status: http.StatusBadRequest, Detail: detail, Err: err}
}
