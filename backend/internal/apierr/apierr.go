// Package apierr answers errors in FastAPI's shape: {"detail": "<German text or code>"}, and a list of what was wrong
// for a 422.
//
// From the budget's backend-go, c6e67bc.
package apierr

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/validation"
)

// Error is an error answer. Returned from a Huma handler it is written as it is (huma.StatusError), with Headers
// (huma.HeadersError). Detail is the text, or a 422's list.
type Error struct {
	Status  int         `json:"-"`
	Detail  any         `json:"detail"`
	Headers http.Header `json:"-"`
}

func (e *Error) Error() string {
	if text, ok := e.Detail.(string); ok {
		return text
	}
	// A validation failure: the list of what was wrong
	return http.StatusText(e.Status)
}

func (e *Error) GetStatus() int          { return e.Status }
func (e *Error) GetHeaders() http.Header { return e.Headers }

// New is the refusal with this text (Python's HTTPException).
func New(status int, detail string) error { return &Error{Status: status, Detail: detail} }

// Write answers err where no handler returns it (a middleware): an *Error as it is, anything else as a 500, logged
// with its text (newError), which the answer doesn't have (api.faults writes it).
func Write(api huma.API, ctx huma.Context, err error) {
	var e *Error
	if !errors.As(err, &e) {
		_ = huma.WriteErr(api, ctx, http.StatusInternalServerError, "unexpected error occurred", err)
		return
	}
	for name, values := range e.Headers {
		for _, v := range values {
			ctx.AppendHeader(name, v)
		}
	}
	ctx.SetHeader("Content-Type", "application/json")
	ctx.SetStatus(e.Status)
	_ = api.Marshal(ctx.BodyWriter(), "application/json", e)
}

// How Huma words a missing property (validation.MsgExpectedRequiredProperty)
const (
	missingPrefix = "expected required property "
	missingSuffix = " to be present"
)

// ValidationItem is one entry of a 422's detail list: FastAPI's shape, but never with the value that was sent.
type ValidationItem struct {
	Type string `json:"type"`
	Loc  []any  `json:"loc"`
	Msg  string `json:"msg"`
}

func init() {
	// Huma's own failures (validation, an unreadable body, ...) answer in the contract's shape
	huma.NewError = newError
	// Arrays are never null in the document
	huma.DefaultArrayNullable = false
}

func newError(status int, msg string, errs ...error) huma.StatusError {
	if status >= http.StatusInternalServerError {
		// What a handler returned that isn't an answer of its own: the text of the errors only,
		// never the request
		attrs := []any{"status", status}
		hungUp := false
		for _, err := range errs {
			if err != nil {
				attrs = append(attrs, "error", err.Error())
				hungUp = hungUp || errors.Is(err, context.Canceled)
			}
		}
		// A client that went away mid-request (a page left while loading) is no fault of the app; nobody reads the 500
		if hungUp {
			slog.Debug(msg, attrs...)
		} else {
			slog.Error(msg, attrs...)
		}
	}
	// Huma answers a body that isn't JSON, or is missing, with 400; here that is a 422, too
	switch {
	case status == http.StatusBadRequest && msg == "validation failed":
		return &Error{Status: http.StatusUnprocessableEntity, Detail: []ValidationItem{
			{Type: "json_invalid", Loc: []any{"body"}, Msg: "JSON decode error"},
		}}
	case status == http.StatusBadRequest && msg == "request body is required":
		return &Error{Status: http.StatusUnprocessableEntity, Detail: []ValidationItem{
			{Type: "missing", Loc: []any{"body"}, Msg: "Field required"},
		}}
	case status != http.StatusUnprocessableEntity:
		return &Error{Status: status, Detail: msg}
	}
	items := make([]ValidationItem, 0, len(errs))
	for _, err := range errs {
		if err == nil {
			continue
		}
		item := ValidationItem{Type: "invalid", Loc: []any{"body"}, Msg: invalidValue}
		var detailer huma.ErrorDetailer
		if errors.As(err, &detailer) {
			d := detailer.ErrorDetail()
			item.Msg, item.Loc = safeMessage(d.Message), location(d.Location)
			if rule, ok := strings.CutPrefix(d.Message, valueError); ok && ownRules[rule] {
				item.Type, item.Msg = "value_error", d.Message
			}
		}
		if strings.HasPrefix(item.Msg, missingPrefix) && strings.HasSuffix(item.Msg, missingSuffix) {
			// Huma reports the object, and names the property in the text; a 422's loc names the property
			name := strings.TrimSuffix(strings.TrimPrefix(item.Msg, missingPrefix), missingSuffix)
			item.Type, item.Loc, item.Msg = "missing", append(item.Loc, name), "Field required"
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		items = append(items, ValidationItem{Type: "invalid", Loc: []any{"body"}, Msg: msg})
	}
	return &Error{Status: status, Detail: items}
}

// valueError starts the message of one of the app's own rules (schemas.py's validators), as pydantic words it. Only
// these fixed texts pass: none repeats what was sent.
const valueError = "Value error, "

var ownRules = map[string]bool{
	"Firma fehlt": true, "Titel fehlt": true, "Name fehlt": true, "Ungültige E-Mail-Adresse": true,
	"Der Link muss mit http:// oder https:// beginnen": true,
}

// Rule is the failure of one of the app's own rules at location ("body.name"), for a field's Resolve.
func Rule(location, text string) error {
	return &huma.ErrorDetail{Location: location, Message: valueError + text}
}

// invalidValue stands for a message that could repeat what was sent or show Go's insides: a decoder's, or an error
// that says nothing about where it is.
const invalidValue = "Invalid value"

var (
	// quoting are Huma's messages that go on with a parser's error, which can quote the value: cut off before it
	quoting = []string{
		validation.MsgExpectedRFC5322Email, validation.MsgExpectedRFC3986URI, validation.MsgExpectedRFC4122UUID,
		validation.MsgExpectedRegexp, validation.MsgExpectedDuration,
	}
	// own are Huma's other messages: what they fill in comes from the schema
	own = templates(
		validation.MsgUnexpectedProperty, validation.MsgExpectedRFC3339DateTime, validation.MsgExpectedRFC1123DateTime,
		validation.MsgExpectedRFC3339Date, validation.MsgExpectedRFC3339Time, validation.MsgExpectedRFC5322EmailBare,
		validation.MsgExpectedRFC5890Hostname, validation.MsgExpectedRFC2673IPv4, validation.MsgExpectedRFC2373IPv6,
		validation.MsgExpectedRFCIPAddr, validation.MsgExpectedRFC3986AbsoluteURI, validation.MsgExpectedRFC6570URITemplate,
		validation.MsgExpectedRFC6901JSONPointer, validation.MsgExpectedRFC6901RelativeJSONPointer,
		validation.MsgExpectedMatchAtLeastOneSchema, validation.MsgExpectedMatchExactlyOneSchema,
		validation.MsgExpectedNotMatchSchema, validation.MsgExpectedPropertyNameInObject, validation.MsgExpectedBoolean,
		validation.MsgExpectedNull, validation.MsgExpectedNumber, validation.MsgExpectedInteger, validation.MsgExpectedString,
		validation.MsgExpectedBase64String, validation.MsgExpectedArray, validation.MsgExpectedObject,
		validation.MsgExpectedArrayItemsUnique, validation.MsgExpectedOneOf, validation.MsgExpectedConst,
		validation.MsgExpectedMinimumNumber, validation.MsgExpectedExclusiveMinimumNumber,
		validation.MsgExpectedMaximumNumber, validation.MsgExpectedExclusiveMaximumNumber,
		validation.MsgExpectedNumberBeMultipleOf, validation.MsgExpectedMinLength, validation.MsgExpectedMaxLength,
		validation.MsgExpectedBePattern, validation.MsgExpectedMatchPattern, validation.MsgExpectedMinItems,
		validation.MsgExpectedMaxItems, validation.MsgExpectedMinProperties, validation.MsgExpectedMaxProperties,
		validation.MsgExpectedRequiredProperty, validation.MsgExpectedDependentRequiredProperty,
		// Huma's for parameters, which it has no names for
		"required %s parameter is missing", "unknown query parameter", "invalid integer", "invalid float",
		"invalid floating value", "invalid boolean", "expected at most one value, but received multiple values",
	)
)

// templates matches any of these format strings, whatever is filled in.
func templates(formats ...string) *regexp.Regexp {
	verb := regexp.MustCompile(`%[a-z]`)
	patterns := make([]string, len(formats))
	for i, format := range formats {
		parts := verb.Split(format, -1)
		for j := range parts {
			parts[j] = regexp.QuoteMeta(parts[j])
		}
		patterns[i] = strings.Join(parts, ".*")
	}
	return regexp.MustCompile(`(?s)^(?:` + strings.Join(patterns, "|") + `)$`)
}

// safeMessage is msg if it is one of Huma's own, without the part that could quote the value.
func safeMessage(msg string) string {
	// First: "expected string to be %s" would take these whole
	for _, format := range quoting {
		start := strings.TrimSuffix(format, ": %v")
		if strings.HasPrefix(msg, start+": ") {
			return start
		}
	}
	if own.MatchString(msg) {
		return msg
	}
	return invalidValue
}

// location turns Huma's "body.items[2].title" into a 422's loc, ["body", "items", 2, "title"].
func location(path string) []any {
	loc := []any{}
	for _, part := range strings.Split(path, ".") {
		name, rest, _ := strings.Cut(part, "[")
		if name != "" {
			loc = append(loc, name)
		}
		for rest != "" {
			index, more, _ := strings.Cut(rest, "]")
			if n, err := strconv.Atoi(index); err == nil {
				loc = append(loc, n)
			} else {
				loc = append(loc, index)
			}
			_, rest, _ = strings.Cut(more, "[")
		}
	}
	if len(loc) == 0 {
		loc = append(loc, "body")
	}
	return loc
}

// Schema is what the API documents for an error: only the 422, as HTTPValidationError. The other
// refusals' {"detail": text} stay undocumented there, as in FastAPI's document.
func (Error) Schema(r huma.Registry) *huma.Schema {
	m := r.Map()
	m["ValidationError"] = &huma.Schema{
		Type:     "object",
		Required: []string{"loc", "msg", "type"},
		Properties: map[string]*huma.Schema{
			"loc":   {Type: "array", Items: &huma.Schema{AnyOf: []*huma.Schema{{Type: "string"}, {Type: "integer"}}}},
			"msg":   {Type: "string"},
			"type":  {Type: "string"},
			"input": {},
			"ctx":   {Type: "object"},
		},
	}
	m["HTTPValidationError"] = &huma.Schema{
		Type: "object",
		Properties: map[string]*huma.Schema{
			"detail": {Type: "array", Items: &huma.Schema{Ref: "#/components/schemas/ValidationError"}},
		},
	}
	return &huma.Schema{Ref: "#/components/schemas/HTTPValidationError"}
}
