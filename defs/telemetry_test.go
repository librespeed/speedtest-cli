package defs

import "testing"

// The share link is passed on to other people, and the results are sent with
// the whole server URL.
func TestShareLinkLeavesOutTheCredentials(t *testing.T) {
	const secret = "https://user:password@example.com:8443/speed?key=secret#part"

	for _, tc := range []struct{ server, path, share string }{
		{"https://example.com", "https://example.com/results/telemetry.php", "https://example.com/results/"},
		{secret, "https://user:password@example.com:8443/speed/results/telemetry.php?key=secret#part", "https://example.com:8443/speed/results/"},
	} {
		s := TelemetryServer{Server: tc.server, Path: "/results/telemetry.php", Share: "/results/"}

		if u, err := s.GetPath(); err != nil || u.String() != tc.path {
			t.Errorf("GetPath() of %s = %v, %v, want %s", tc.server, u, err, tc.path)
		}
		if u, err := s.GetShare(); err != nil || u.String() != tc.share {
			t.Errorf("GetShare() of %s = %v, %v, want %s", tc.server, u, err, tc.share)
		}
	}
}
