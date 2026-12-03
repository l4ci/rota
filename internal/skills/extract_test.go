package skills

import "testing"

func TestCacheName(t *testing.T) {
	const digest = "abcdef0123456789"
	for _, tc := range []struct {
		version, digest, want string
	}{
		{"v1.2.3", digest, "1.2.3-abcdef012345"},
		{"dev", digest, "dev-abcdef012345"},
		{"(devel)", digest, "_devel_-abcdef012345"},
		{"1.2.3-dev", digest, "1.2.3-dev-abcdef012345"},
		{"0.0.0-20261128000000-abcdef123456", digest, "0.0.0-20261128000000-abcdef123456-abcdef012345"},
		{"0.0.0-20261128000000-abcdef123456+dirty", digest, "0.0.0-20261128000000-abcdef123456+dirty-abcdef012345"},
		{" v1/2:3 ", digest, "1_2_3-abcdef012345"},
		{"", digest, "abcdef012345"},
		{".-", digest, "abcdef012345"},
		{"dev", "abc", "dev-abc"},
	} {
		t.Run(tc.version+"/"+tc.digest, func(t *testing.T) {
			if got := CacheName(tc.version, tc.digest); got != tc.want {
				t.Errorf("CacheName(%q, %q) = %q; want %q", tc.version, tc.digest, got, tc.want)
			}
		})
	}
}
