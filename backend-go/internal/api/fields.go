// Fields of request bodies that Huma's tags can't describe: values where "not sent" and null differ, and the app's own
// rules (schemas.py's validators).
//
// From the budget's backend-go, c6e67bc.

package api

import (
	"encoding/json"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/apierr"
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
	email := pytext.Lower(pytext.Strip(*c.Value))
	switch {
	case email == "":
		c.Value = nil
	case !strings.Contains(email, "@") || strings.HasPrefix(email, "@") || strings.HasSuffix(email, "@"):
		return []error{apierr.Rule(path.String(), "Ungültige E-Mail-Adresse")}
	default:
		c.Value = &email
	}
	return nil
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
