package reminders

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
)

// At the start and then every 15 minutes; an error or a panic of one check doesn't end the next.
func TestTheLoopChecksEveryQuarterOfAnHour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var checked []time.Duration
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			loop(ctx, func(context.Context) error {
				checked = append(checked, time.Since(start))
				switch len(checked) {
				case 2:
					return errors.New("no database")
				case 3:
					panic("a bug")
				}
				// A check that takes its time: the next is 15 minutes after its end
				if len(checked) == 4 {
					time.Sleep(time.Minute)
				}
				return nil
			}, func(context.Context) (time.Duration, error) { return CheckInterval, nil })
		}()
		time.Sleep(62 * time.Minute)
		stop()
		synctest.Wait()
		<-ended
		want := []time.Duration{0, 15 * time.Minute, 30 * time.Minute, 45 * time.Minute, 61 * time.Minute}
		if !reflect.DeepEqual(checked, want) {
			t.Errorf("checked at %v", checked)
		}
	})
}

// The next check is when the caller says; without an answer, after 15 minutes.
func TestTheLoopWaitsUntilTheNextTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var checked []time.Duration
		ctx, stop := context.WithCancel(t.Context())
		go loop(ctx, func(context.Context) error {
			checked = append(checked, time.Since(start))
			return nil
		}, func(context.Context) (time.Duration, error) {
			if len(checked) == 1 {
				return 4 * time.Minute, nil
			}
			return 0, errors.New("no database")
		})
		time.Sleep(20 * time.Minute)
		stop()
		synctest.Wait()
		if want := []time.Duration{0, 4 * time.Minute, 19 * time.Minute}; !reflect.DeepEqual(checked, want) {
			t.Errorf("checked at %v", checked)
		}
	})
}
