package recur

import (
	"reflect"
	"strings"
	"testing"
)

// cron runs these only when day-of-month and weekday both match, since one
// of the two fields starts with "*"; launchd starts a job when either does.
func TestCalendarRefusesDayAndWeekday(t *testing.T) {
	for _, s := range []string{"0 9 */2 * 1", "0 9 1 * */2", "0 0 */100,1-7 * 1"} {
		got, err := calendar(strings.Fields(s))
		if err == nil {
			t.Errorf("calendar(%q) = %d intervals and no error; want it refused", s, len(got))
		}
		if err := CheckSchedule("cron", s); err != nil {
			t.Errorf("cron refused %q: %v", s, err)
		}
	}
	// A star field that matches every day restricts nothing.
	if got := cal(t, "0 9 */1 * 1"); !reflect.DeepEqual(got, []map[string]int{{"Minute": 0, "Hour": 9, "Weekday": 1}}) {
		t.Errorf("*/1 day-of-month = %v, want the weekday alone", got)
	}
	if got := cal(t, "0 9 1 * */1"); !reflect.DeepEqual(got, []map[string]int{{"Minute": 0, "Hour": 9, "Day": 1}}) {
		t.Errorf("*/1 weekday = %v, want the day alone", got)
	}
	// Neither field starts with "*": cron runs on either, and so do the intervals.
	if got := cal(t, "0 9 1 * 1"); len(got) != 2 {
		t.Errorf("1 * 1 = %v, want one interval for the day and one for the weekday", got)
	}
}
