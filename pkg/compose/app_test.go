package compose

import "testing"

func TestParseAppRefTagAndDigest(t *testing.T) {
	const digest = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, c := range []struct{ ref, tag, digest string }{
		{"reg.io/factory/app:v1", "v1", ""},
		{"reg.io/factory/app@" + digest, "@", digest},
		{"reg.io/factory/app:v1@" + digest, "v1@", digest},
	} {
		r, err := ParseAppRef(c.ref)
		if err != nil {
			t.Fatalf("%s: %v", c.ref, err)
		}
		if r.Tag != c.tag || r.Digest.String() != c.digest {
			t.Errorf("%s: got tag %q digest %q, want %q %q", c.ref, r.Tag, r.Digest, c.tag, c.digest)
		}
	}
}

func TestParseAppRefWithoutName(t *testing.T) {
	for _, ref := range []string{"reg.io", "reg.io/", "reg.io/.", "reg.io/..", "reg.io/.:v1", "reg.io@sha256:0123"} {
		if r, err := ParseAppRef(ref); err == nil {
			t.Errorf("%s: parsed as %+v, want an error", ref, r)
		}
	}
}
