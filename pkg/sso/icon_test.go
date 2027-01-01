package sso

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func svgDataURL(svg string) string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}

func TestAllowedIconDataURLs(t *testing.T) {
	tests := []struct {
		name string
		data string
	}{
		{"svg", svgDataURL(`<svg xmlns="http://www.w3.org/2000/svg"><defs><linearGradient id="g"/></defs><path fill="url(#g)"/><use href="#g"/></svg>`)},
		{"png", "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nrest"))},
		{"jpeg", "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, 0xd9})},
		{"webp", "data:image/webp;base64," + base64.StdEncoding.EncodeToString([]byte("RIFF\x00\x00\x00\x00WEBP"))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := validateIconDataURL(test.data); err != nil {
				t.Fatalf("allowed icon rejected: %v", err)
			}
		})
	}
}

func TestIconDataURLRejectsUnsafeOrInvalidContent(t *testing.T) {
	unsafeSVG := []string{
		`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><foreignObject/></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><image href="https://example.com/x.png"/></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><style>@import "https://example.com/x.css";</style></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg"><path fill="url(https://example.com/x.svg#g)"/></svg>`,
		`<!DOCTYPE svg><svg xmlns="http://www.w3.org/2000/svg"/>`,
		`<svg xmlns="http://www.w3.org/2000/svg">`,
	}
	for _, svg := range unsafeSVG {
		if _, err := validateIconDataURL(svgDataURL(svg)); err == nil {
			t.Errorf("unsafe SVG accepted")
		}
	}
	oversized := bytes.Repeat([]byte("x"), maxIconBytes+1)
	if _, err := validateIconDataURL("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(oversized)); err == nil {
		t.Fatal("oversized icon accepted")
	}
	invalid := []string{
		"https://example.com/icon.png",
		"data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==",
		"data:image/svg+xml,<svg/>",
		"data:image/svg+xml;base64,not-base64!",
		"data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not a png")),
	}
	for _, data := range invalid {
		if _, err := validateIconDataURL(data); err == nil {
			t.Errorf("invalid icon data URL accepted")
		}
	}
}
