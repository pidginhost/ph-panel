package account

import "testing"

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
