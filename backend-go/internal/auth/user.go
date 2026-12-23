package auth

import "github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"

// User is a person's row in users (models.User), the columns the rules read.
type User struct {
	ID   int64
	Name string
	// IsAdmin: a parent in the family hub
	IsAdmin        bool
	Email          *string
	WantsReminders bool
	// EmailFromHub: the address comes from the family hub, and is changed there
	EmailFromHub bool
	// Theme is the look as the row has it; "" for none, which shows as "aurora"
	Theme string
}

// FromRow is the person of a users row.
func FromRow(row q.User) *User {
	user := &User{
		ID: row.ID, Name: row.Name, IsAdmin: row.IsAdmin, WantsReminders: row.WantsReminders,
		EmailFromHub: row.EmailFromHub, Theme: row.Theme.String,
	}
	if row.Email.Valid {
		user.Email = &row.Email.String
	}
	return user
}
