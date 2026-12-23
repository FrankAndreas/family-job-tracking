// Fields of request bodies that Huma's tags can't describe: values where "not sent" and null differ, and the app's own
// rules (schemas.py's validators).
//
// From the budget's backend-go, c6e67bc.

package api

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/validation"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/stored"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

// change is a value a change may leave as it is (not sent), take away (null) or set.
type change[T any] struct {
	Set   bool
	Value *T
}

// UnmarshalJSON implements json.Unmarshaler.
func (c *change[T]) UnmarshalJSON(raw []byte) error {
	c.Set = true
	return json.Unmarshal(raw, &c.Value)
}

// flagChange is the change of a yes or no.
type flagChange struct{ change[bool] }

// Schema implements huma.SchemaProvider.
func (flagChange) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeBoolean, Nullable: true}
}

// emailChange is the change of an address: trimmed and in lower case, "" for none (clean_email).
type emailChange struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (emailChange) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Nullable: true}
}

// Resolve implements huma.ResolverWithPath.
func (c *emailChange) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	if c.Value == nil {
		return nil
	}
	email, errs := cleanEmail(*c.Value, path)
	c.Value = nil
	if email != "" {
		c.Value = &email
	}
	return errs
}

// cleanEmail is clean_email: the address trimmed and in lower case, "" for none.
func cleanEmail(value string, path *huma.PathBuffer) (string, []error) {
	email := pytext.Lower(pytext.Strip(value))
	if email != "" && (!strings.Contains(email, "@") || strings.HasPrefix(email, "@") || strings.HasSuffix(email, "@")) {
		return "", []error{apierr.Rule(path.String(), "Ungültige E-Mail-Adresse")}
	}
	return email, nil
}

// inboundAddress is the change of the inbound address: unlike a person's, "" is stored, and only null changes nothing.
type inboundAddress struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (inboundAddress) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Nullable: true}
}

// Resolve implements huma.ResolverWithPath.
func (c *inboundAddress) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	if c.Value == nil {
		return nil
	}
	email, errs := cleanEmail(*c.Value, path)
	c.Value = &email
	return errs
}

// nameChange is the change of a name of at most 50 characters, trimmed and not empty (clean_name).
type nameChange struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (nameChange) Schema(huma.Registry) *huma.Schema {
	max := 50
	return &huma.Schema{Type: huma.TypeString, Nullable: true, MaxLength: &max}
}

// Resolve implements huma.ResolverWithPath.
func (c *nameChange) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	if c.Value == nil {
		return nil
	}
	name := pytext.Strip(*c.Value)
	if name == "" {
		return []error{apierr.Rule(path.String(), "Name fehlt")}
	}
	c.Value = &name
	return nil
}

// The longest a text field may be, in characters before anything is trimmed (0: any length).
type (
	limit     interface{ max() int }
	max50     struct{}
	max200    struct{}
	max500    struct{}
	unlimited struct{}
)

func (max50) max() int     { return 50 }
func (max200) max() int    { return 200 }
func (max500) max() int    { return 500 }
func (unlimited) max() int { return 0 }

func textSchema(max int, nullable bool) *huma.Schema {
	schema := &huma.Schema{Type: huma.TypeString, Nullable: nullable}
	if max > 0 {
		schema.MaxLength = &max
	}
	return schema
}

// notNull refuses a null where the field may only be left out: Huma itself lets one pass.
func notNull[T any](c change[T], path *huma.PathBuffer) []error {
	if c.Set && c.Value == nil {
		return []error{&huma.ErrorDetail{Location: path.String(), Message: validation.MsgExpectedString}}
	}
	return nil
}

// lowered is lower_strip.
func lowered(value *string) {
	if value != nil {
		*value = pytext.Lower(pytext.Strip(*value))
	}
}

// textIn is a new row's text: not null.
type textIn[L limit] struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (textIn[L]) Schema(huma.Registry) *huma.Schema {
	var l L
	return textSchema(l.max(), false)
}

// Resolve implements huma.ResolverWithPath.
func (c *textIn[L]) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	return notNull(c.change, path)
}

// lowerIn is a textIn that is trimmed and in lower case.
type lowerIn[L limit] struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (lowerIn[L]) Schema(huma.Registry) *huma.Schema {
	var l L
	return textSchema(l.max(), false)
}

// Resolve implements huma.ResolverWithPath.
func (c *lowerIn[L]) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	lowered(c.Value)
	return notNull(c.change, path)
}

// textPatch is the change of a text; null changes nothing.
type textPatch[L limit] struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (textPatch[L]) Schema(huma.Registry) *huma.Schema {
	var l L
	return textSchema(l.max(), true)
}

// lowerPatch is a textPatch that is trimmed and in lower case.
type lowerPatch[L limit] struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (lowerPatch[L]) Schema(huma.Registry) *huma.Schema {
	var l L
	return textSchema(l.max(), true)
}

// Resolve implements huma.ResolverWithPath.
func (c *lowerPatch[L]) Resolve(huma.Context, *huma.PathBuffer) []error {
	lowered(c.Value)
	return nil
}

// cleanCompany is clean_company: trimmed, and not empty.
func cleanCompany(value *string, path *huma.PathBuffer) []error {
	if value == nil {
		return nil
	}
	if *value = pytext.Strip(*value); *value == "" {
		return []error{apierr.Rule(path.String(), "Firma fehlt")}
	}
	return nil
}

// companyIn is a new application's company.
type companyIn struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (companyIn) Schema(huma.Registry) *huma.Schema { return textSchema(200, false) }

// Resolve implements huma.ResolverWithPath.
func (c *companyIn) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	return cleanCompany(c.Value, path)
}

// companyPatch is the change of a company.
type companyPatch struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (companyPatch) Schema(huma.Registry) *huma.Schema { return textSchema(200, true) }

// Resolve implements huma.ResolverWithPath.
func (c *companyPatch) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	return cleanCompany(c.Value, path)
}

// enumSchema is one of these texts.
func enumSchema(values []string, nullable bool) *huma.Schema {
	schema := &huma.Schema{Type: huma.TypeString, Nullable: nullable}
	for _, value := range values {
		schema.Enum = append(schema.Enum, value)
	}
	schema.PrecomputeMessages()
	return schema
}

// channels is models.Channel.
var channels = []string{"email", "portal", "post", "in_person", "other"}

type channelIn struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (channelIn) Schema(huma.Registry) *huma.Schema { return enumSchema(channels, false) }

// Resolve implements huma.ResolverWithPath.
func (c *channelIn) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	return notNull(c.change, path)
}

type channelPatch struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (channelPatch) Schema(huma.Registry) *huma.Schema { return enumSchema(channels, true) }

type eventTypePatch struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (eventTypePatch) Schema(huma.Registry) *huma.Schema { return enumSchema(eventTypes, true) }

// timePatch is the change of an event's time, read as datetime.fromisoformat does.
type timePatch struct {
	change[string]
	at pytext.ISOTime
}

// Schema implements huma.SchemaProvider.
func (timePatch) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Nullable: true}
}

// Resolve implements huma.ResolverWithPath.
func (c *timePatch) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	if c.Value == nil {
		return nil
	}
	at, ok := pytext.FromISO(*c.Value)
	if !ok {
		return []error{&huma.ErrorDetail{Location: path.String(), Message: "Input should be a valid datetime"}}
	}
	c.at = at
	return nil
}

// cleanLink is clean_link: a trimmed http(s) link; anything else is refused.
func cleanLink(value *string, path *huma.PathBuffer) []error {
	if value == nil {
		return nil
	}
	*value = pytext.Strip(*value)
	lower := pytext.Lower(*value)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") || pytext.Len(*value) <= len("https://") {
		return []error{apierr.Rule(path.String(), "Der Link muss mit http:// oder https:// beginnen")}
	}
	return nil
}

// linkIn is a link that must be there.
type linkIn struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (linkIn) Schema(huma.Registry) *huma.Schema { return textSchema(500, false) }

// Resolve implements huma.ResolverWithPath.
func (c *linkIn) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	if c.Value == nil {
		return notNull(c.change, path)
	}
	return cleanLink(c.Value, path)
}

// linkPatch is the change of a link; null changes nothing.
type linkPatch struct{ change[string] }

// Schema implements huma.SchemaProvider.
func (linkPatch) Schema(huma.Registry) *huma.Schema { return textSchema(500, true) }

// Resolve implements huma.ResolverWithPath.
func (c *linkPatch) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	return cleanLink(c.Value, path)
}

// dateChange is the change of a date, "YYYY-MM-DD"; null takes it away.
type dateChange struct {
	change[string]
	date stored.NullDate
}

// Schema implements huma.SchemaProvider.
func (dateChange) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Format: "date", Nullable: true}
}

// Resolve implements huma.ResolverWithPath.
func (c *dateChange) Resolve(_ huma.Context, path *huma.PathBuffer) []error {
	if c.Value == nil {
		return nil
	}
	day, err := time.Parse(time.DateOnly, *c.Value)
	// Python's years start at 1
	if err != nil || day.Year() < 1 {
		return []error{&huma.ErrorDetail{Location: path.String(), Message: validation.MsgExpectedRFC3339Date}}
	}
	c.date = stored.NullDate{V: stored.Date{Time: day}, Valid: true}
	return nil
}
