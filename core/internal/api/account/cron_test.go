package account

import (
	"strings"
	"testing"
)

func TestValidateCronSchedule(t *testing.T) {
	cases := []struct {
		in      string
		wantErr string
	}{
		{"@hourly", ""},
		{"@daily", ""},
		{"@reboot", ""},
		{"*/15 * * * *", ""},
		{"0 3 * * *", ""},
		{"0 3 * * mon-fri", ""},
		{"", "schedule_required"},
		{"@every-day", "invalid_cron_field_count"},
		{"0 3 * *", "invalid_cron_field_count"},
		{"0 3 * * * *", "invalid_cron_field_count"},
		{"0 3 ! * *", "invalid_cron_field"},
	}
	for _, c := range cases {
		got := validateCronSchedule(c.in)
		if got != c.wantErr {
			t.Errorf("validateCronSchedule(%q) = %q, want %q", c.in, got, c.wantErr)
		}
	}
}

// Each verdict is the one of the cron daemons of Debian 13, Ubuntu 24.04 and
// 26.04 and AlmaLinux 10 on the same line. They ignore an account's whole
// file over one line they refuse.
func TestValidateCronScheduleMatchesTheDaemons(t *testing.T) {
	for _, s := range []string{
		"* * * * *", "59 23 31 12 7", "* * * * 0-7", "5-1 * * * *", "10-10 * * * *",
		"*/61 * * * *", "0-30/5 * * * *", "1,2,3 * * * *", "*,5 * * * *", "05 * * * *", "*/5,3-9/2 * * * *",
		"* * * JAN *", "* * * jan-mar/2 *", "* * * nov-jan *", "* * * * MON-FRI", "* * * * sat-sun",
		"* * * * 1-fri", "* * * * mon,wed,fri", "*\t* *  * *",
	} {
		if got := validateCronSchedule(s); got != "" {
			t.Errorf("validateCronSchedule(%q) = %q, want it accepted", s, got)
		}
	}
	for _, s := range []string{
		"60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *", "* * * 0 *", "* * * 13 *", "* * * * 8",
		"99 * * * *", "5-60 * * * *", "0,60 * * * *", "foo * * * *", "1a * * * *", "jan * * * *",
		"* mon * * *", "* * * january *", "* * * mon *", "* * * * jan", "* * * * monday",
		"*/4294967296 * * * *", strings.Repeat("1,", 128) + "1 * * * *",
		"*/0 * * * *", "0-30/0 * * * *", "5/10 * * * *", "* * * * mon/2", "* * * * */mon", "*/ * * * *", "1/2/3 * * * *",
		"1,,2 * * * *", ",1 * * * *", "1, * * * *", "1- * * * *", "/5 * * * *",
		// Refused by some of the daemons.
		"**/5 * * * *", "*5 * * * *", "1-2-3 * * * *", "*/5/2 * * * *", "-1 * * * *",
		// Only spaces and tabs separate fields; a line break ends the job's line.
		"* *\n* * *", "* *\u00a0* * * *", "99999999999999999999 * * * *",
	} {
		if got := validateCronSchedule(s); got != "invalid_cron_field" && got != "invalid_cron_field_count" {
			t.Errorf("validateCronSchedule(%q) = %q, want it refused", s, got)
		}
	}
}

func TestContainsCronLineBreak(t *testing.T) {
	for _, s := range []string{"echo hi\nrm -rf /", "ok\rfoo", "boom\x00", "\n"} {
		if !containsCronLineBreak(s) {
			t.Errorf("containsCronLineBreak(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"echo hi", "/usr/bin/php script.php", "find . -name '*.tmp' -delete"} {
		if containsCronLineBreak(s) {
			t.Errorf("containsCronLineBreak(%q) = true, want false", s)
		}
	}
}
