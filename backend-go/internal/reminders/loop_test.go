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
			})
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
