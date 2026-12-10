package web

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cluion/cluvarc/internal/textvalue"
)

type source string

const (
	fromPath   source = "path"
	fromQuery  source = "query"
	fromHeader source = "header"
	fromForm   source = "form"
)

var sources = [...]source{fromPath, fromQuery, fromHeader, fromForm}

var timeType = reflect.TypeFor[time.Time]()

func (s source) label() string {
	switch s {
	case fromHeader:
		return "header"
	case fromForm:
		return "form field"
	}
	return string(s) + " parameter"
}

type param struct {
	src   source
	name  string
	index int
	// emptyUnset is true for fields other than plain strings, which an empty value, such as from a blank number input, leaves unset.
	emptyUnset bool
}

// binder fills In from a request using field metadata analyzed once at registration.
type binder struct {
	params []param
	query  bool
	form   bool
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
				return nil, fmt.Errorf("embedded field %s: path, query, header and form tags work only on top-level fields", f.Name)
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
		b.form = b.form || src == fromForm
		b.params = append(b.params, param{src: src, name: name, index: i, emptyUnset: f.Type.Kind() != reflect.String || textvalue.IsTextUnmarshaler(f.Type)})
	}
	// net/http reads a urlencoded form body only for these methods.
	if b.form && method != http.MethodPost && method != http.MethodPut && method != http.MethodPatch {
		return nil, fmt.Errorf("%s handlers have no form fields, since a form body is read only for POST, PUT and PATCH; use query tags", method)
	}
	if len(bodyFields) == 0 {
		return b, nil
	}
	if b.form {
		return nil, fmt.Errorf("field %s: an input with form fields reads no JSON body; tag the field or exclude it with json:\"-\"", bodyFields[0].Name)
	}
	if method == http.MethodGet || method == http.MethodHead {
		return nil, fmt.Errorf("field %s: %s handlers cannot read a request body; tag it with path, query or header", bodyFields[0].Name, method)
	}
	b.body = true
	if len(b.params) > 0 {
		fields := make([]reflect.StructField, len(bodyFields))
		for i, f := range bodyFields {
			fields[i] = reflect.StructField{Name: f.Name, Type: f.Type, Tag: f.Tag}
			if f.Anonymous {
				if !f.IsExported() && f.Type.Kind() != reflect.Struct {
					return nil, fmt.Errorf("embedded field %s: an unexported type must be a struct embedded by value when the input also has path, query or header fields", f.Name)
				}
				fields[i].Name, fields[i].Tag = standIn(t, f)
			}
			b.bodyIdx = append(b.bodyIdx, f.Index[0])
		}
		b.bodyType = reflect.StructOf(fields)
		// An empty object reports the JSON mistakes of the body fields now rather than on the first request, such as an embedded type with its own UnmarshalJSON.
		if err := json.Unmarshal([]byte("{}"), reflect.New(b.bodyType).Interface()); err != nil {
			return nil, fmt.Errorf("body fields: %w", err)
		}
	}
	return b, nil
}

// standIn names the field of bodyType that stands in for the embedded field f, since StructOf cannot embed every type, such as an unexported one or one with methods.
// Its embed option makes JSON read it as it reads the embedded field; one with a JSON name is an ordinary member either way.
func standIn(t reflect.Type, f reflect.StructField) (string, reflect.StructTag) {
	name := "Embedded" + f.Name
	for _, taken := t.FieldByName(name); taken; _, taken = t.FieldByName(name) {
		name += "_"
	}
	tag, _ := f.Tag.Lookup("json")
	if tag != "" && !strings.HasPrefix(tag, ",") {
		return name, f.Tag
	}
	return name, reflect.StructTag("json:" + strconv.Quote(",embed"+tag))
}

// copyBody sets dst, a body field of In, to src; reflect cannot set an embedded field of an unexported type as a whole, so it copies the fields that JSON can fill instead.
func copyBody(dst, src reflect.Value) {
	if dst.CanSet() {
		dst.Set(src)
		return
	}
	for i := range dst.NumField() {
		if f := dst.Type().Field(i); f.IsExported() || f.Anonymous && f.Type.Kind() == reflect.Struct {
			copyBody(dst.Field(i), src.Field(i))
		}
	}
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
			return "", "", fmt.Errorf("field %s: use only one of the path, query, header and form tags", f.Name)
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
	if b.form {
		if err := parseForm(w, r, cfg.maxBody); err != nil {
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
		if raw == "" && p.emptyUnset {
			continue
		}
		// A JSON body must be valid UTF-8 too, and a bound string may end up in a JSON response.
		if !utf8.ValidString(raw) {
			return NewError(http.StatusBadRequest, fmt.Sprintf("%s %q must be valid UTF-8", p.src.label(), p.name))
		}
		if err := textvalue.Set(in.Field(p.index), raw); err != nil {
			detail := fmt.Sprintf("invalid %s %q", p.src.label(), p.name)
			if in.Field(p.index).Type() == timeType {
				detail += "; use RFC 3339, such as 2026-12-10T09:00:00Z"
			}
			return &Error{Status: http.StatusBadRequest, Detail: detail, Err: err}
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
	case fromForm:
		vals = r.PostForm[p.name]
	}
	if len(vals) == 0 {
		return "", 0
	}
	return vals[0], len(vals)
}

// formMemory is how much of a multipart form's files is held in memory; the rest goes to temporary files.
const formMemory = 1 << 20

// parseForm reads a urlencoded or multipart form body into r.PostForm; files in a multipart body stay in r.MultipartForm.
func parseForm(w http.ResponseWriter, r *http.Request, limit int64) error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" && mt != "multipart/form-data" {
		return NewError(http.StatusUnsupportedMediaType, "request body must be a form")
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if mt == "multipart/form-data" {
		// The router removes the temporary files when the handler returns.
		err = r.ParseMultipartForm(formMemory)
	} else {
		err = r.ParseForm()
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return &Error{Status: http.StatusRequestEntityTooLarge, Detail: "request body is too large", Err: err}
	case errors.As(err, new(readError)):
		return err
	case err != nil:
		return &Error{Status: http.StatusBadRequest, Detail: "request body is not a valid form", Err: err}
	}
	if r.MultipartForm != nil {
		// Browsers send UTF-8; a file name that is not would fail JSON encoding and most databases later.
		for _, fhs := range r.MultipartForm.File {
			for _, fh := range fhs {
				fh.Filename = strings.ToValidUTF8(fh.Filename, "\uFFFD")
			}
		}
	}
	return nil
}

// Bind fills In from r as typed handlers do, from path, query, header and form fields or the JSON body, and then runs In's Validate method.
// It gives native handlers, such as ones that render HTML forms, the typed handlers' binding; the router's body limit applies.
// Its errors can be returned as they are: *Error with 400, 413 or 415, and validation.Errors from Validate.
// A mistake in In itself, such as a path field the route has no wildcard for, is a plain error.
func Bind[In any](r *http.Request) (In, error) {
	var in In
	t := reflect.TypeFor[In]()
	b, err := cachedBinder(t, r.Method, r.Pattern)
	if err != nil {
		return in, fmt.Errorf("web: Bind[%s]: %w", t, err)
	}
	// The router has already limited the body of a native route, so Bind adds no limit of its own.
	if err := b.bind(nil, r, reflect.ValueOf(&in).Elem(), &typedConfig{maxBody: math.MaxInt64}); err != nil {
		return in, err
	}
	if v, ok := any(&in).(validator); ok {
		if err := v.Validate(); err != nil {
			return in, err
		}
	}
	return in, nil
}

type binderKey struct {
	t               reflect.Type
	method, pattern string
}

type binderResult struct {
	b   *binder
	err error
}

var binders sync.Map // binderKey to binderResult

// cachedBinder analyzes t once per route, as registration does for typed handlers.
func cachedBinder(t reflect.Type, method, pattern string) (*binder, error) {
	key := binderKey{t, method, pattern}
	if v, ok := binders.Load(key); ok {
		res := v.(binderResult)
		return res.b, res.err
	}
	b, err := newBinder(t, method, pattern)
	binders.Store(key, binderResult{b, err})
	return b, err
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
	// Decoding into a pointer tells null, which would leave the input empty, from an object.
	ptr := reflect.New(target.Addr().Type())
	if err := json.UnmarshalRead(body, ptr.Interface(), json.RejectUnknownMembers(!cfg.allowUnknown)); err != nil {
		return bodyError(err)
	}
	if ptr.Elem().IsNil() {
		return NewError(http.StatusBadRequest, "request body must be a JSON object")
	}
	target.Set(ptr.Elem().Elem())
	for i, idx := range b.bodyIdx {
		copyBody(in.Field(idx), target.Field(i))
	}
	return nil
}

func bodyError(err error) error {
	var tooLarge *http.MaxBytesError
	var semantic *json.SemanticError
	var syntactic *jsontext.SyntacticError
	detail := "request body is not valid JSON"
	switch {
	case errors.As(err, &tooLarge):
		return &Error{Status: http.StatusRequestEntityTooLarge, Detail: "request body is too large", Err: err}
	case errors.As(err, new(readError)):
		return err
	case errors.Is(err, io.ErrUnexpectedEOF):
		detail = "request body is empty or incomplete"
	case errors.Is(err, jsontext.ErrDuplicateName) && errors.As(err, &syntactic):
		detail = fmt.Sprintf("duplicate field %q", strings.ReplaceAll(strings.TrimPrefix(string(syntactic.JSONPointer), "/"), "/", "."))
	case errors.As(err, &semantic) && semantic.JSONPointer == "":
		detail = "request body must be a JSON object"
	case errors.As(err, &semantic):
		field := strings.ReplaceAll(strings.TrimPrefix(string(semantic.JSONPointer), "/"), "/", ".")
		detail = fmt.Sprintf("field %q has the wrong type", field)
		if errors.Is(err, json.ErrUnknownName) {
			detail = fmt.Sprintf("unknown field %q", field)
		} else if semantic.GoType == timeType {
			detail += "; use RFC 3339, such as 2026-12-10T09:00:00Z"
		}
	}
	return &Error{Status: http.StatusBadRequest, Detail: detail, Err: err}
}
