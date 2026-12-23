// When the digest goes out (_is_due_today and next_run), in the family's local time.

package reminders

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/db/q"
	"github.com/frankandreas/family-job-tracking/backend-go/internal/localtime"
)

func reminderTime(row q.Setting) (hour, minute int, err error) {
	h, m, _ := strings.Cut(row.ReminderTime, ":")
	hour, errH := strconv.Atoi(h)
	minute, errM := strconv.Atoi(m)
	if errH != nil || errM != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, fmt.Errorf("reminders: the stored reminder time %q is no time", row.ReminderTime)
	}
	return hour, minute, nil
}

func doneOn(row q.Setting, day time.Time) bool {
	return row.LastReminderDate.Valid && row.LastReminderDate.String == day.Format("2006-01-02")
}

// IsDue says whether today's digest is still to be sent and its time has come, as the local clock reads it.
func IsDue(row q.Setting, now time.Time, zone *time.Location) (bool, error) {
	hour, minute, err := reminderTime(row)
	if err != nil {
		return false, err
	}
	local := now.In(zone)
	return !doneOn(row, local) && local.Hour()*60+local.Minute() >= hour*60+minute, nil
}

// NextRun is when the next digest goes out; now, if today's is still pending.
func NextRun(row q.Setting, now time.Time, zone *time.Location) (time.Time, error) {
	due, err := IsDue(row, now, zone)
	if err != nil || due {
		return now, err
	}
	hour, minute, err := reminderTime(row)
	if err != nil {
		return now, err
	}
	day := localtime.Day(now, zone).Time
	if doneOn(row, day) {
		day = day.AddDate(0, 0, 1)
	}
	// A time that comes twice or not at all is taken as Python takes it (fold=0)
	wall := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, time.UTC)
	return localtime.ToUTC(wall, zone), nil
}
