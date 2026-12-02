package gemini

import (
	"strings"
	"testing"
)

func TestLoginRedirectIdentifiesMissingOSID(t *testing.T) {
	for _, tc := range []struct {
		status           int
		location, cookie string
		warn             bool
	}{
		{302, "https://accounts.google.com/ServiceLogin?secret=not-logged", "SAPISID=value", true},
		{302, "https://accounts.google.com/ServiceLogin", "SAPISID=value; OSID=fixture", false},
		{302, "https://accounts.google.com/ServiceLogin", "", false},
		{302, "https://www.google.com/sorry", "SAPISID=value", false},
		{403, "https://accounts.google.com/ServiceLogin", "SAPISID=value", false},
	} {
		err := newAppPageStatusError(tc.status, tc.location, tc.cookie)
		if strings.Contains(err.Error(), "缺 OSID") != tc.warn || strings.Contains(err.Error(), "secret=") || (tc.warn && !IsLoginError(err)) {
			t.Errorf("diagnostic=%v want OSID=%v", err, tc.warn)
		}
	}
}
