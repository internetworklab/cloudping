package sso

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

const maxIconBytes = 128 * 1024

var defaultIconSVG = map[ProviderType]string{
	ProviderTypeGitHub:      `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="#24292f"/><text x="32" y="39" text-anchor="middle" font-family="sans-serif" font-size="22" fill="white">GH</text></svg>`,
	ProviderTypeGoogle:      `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="#ffffff"/><text x="32" y="42" text-anchor="middle" font-family="sans-serif" font-size="34" fill="#4285f4">G</text></svg>`,
	ProviderTypeEntraID:     `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="#2563eb"/><text x="32" y="39" text-anchor="middle" font-family="sans-serif" font-size="22" fill="white">ID</text></svg>`,
	ProviderTypeGenericOIDC: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="#4f46e5"/><text x="32" y="38" text-anchor="middle" font-family="sans-serif" font-size="18" fill="white">OIDC</text></svg>`,
	ProviderTypeVisitor:     `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="#475569"/><circle cx="32" cy="24" r="9" fill="white"/><path d="M15 53c1-12 8-18 17-18s16 6 17 18" fill="white"/></svg>`,
}

func defaultIconDataURL(providerType ProviderType) string {
	svg := defaultIconSVG[providerType]
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}

func validateIconDataURL(dataURL string) (string, error) {
	if !strings.HasPrefix(dataURL, "data:") {
		return "", fmt.Errorf("must be a base64 data URL")
	}
	comma := strings.IndexByte(dataURL, ',')
	if comma < 0 {
		return "", fmt.Errorf("must be a base64 data URL")
	}
	header := dataURL[len("data:"):comma]
	parts := strings.Split(header, ";")
	if len(parts) != 2 || parts[1] != "base64" {
		return "", fmt.Errorf("must use an allowed image MIME type and base64 encoding")
	}
	mediaType := strings.ToLower(parts[0])
	switch mediaType {
	case "image/svg+xml", "image/png", "image/jpeg", "image/webp":
	default:
		return "", fmt.Errorf("image MIME type is not allowed")
	}
	payload := dataURL[comma+1:]
	decoded, err := base64.StdEncoding.Strict().DecodeString(payload)
	if err != nil {
		decoded, err = base64.RawStdEncoding.Strict().DecodeString(payload)
	}
	if err != nil {
		return "", fmt.Errorf("contains invalid base64 data")
	}
	if len(decoded) == 0 {
		return "", fmt.Errorf("image data is empty")
	}
	if len(decoded) > maxIconBytes {
		return "", fmt.Errorf("decoded image exceeds 128 KiB")
	}
	switch mediaType {
	case "image/svg+xml":
		if err := validateSVG(decoded); err != nil {
			return "", err
		}
	case "image/png":
		if !bytes.HasPrefix(decoded, []byte("\x89PNG\r\n\x1a\n")) {
			return "", fmt.Errorf("PNG signature is invalid")
		}
	case "image/jpeg":
		if len(decoded) < 3 || decoded[0] != 0xff || decoded[1] != 0xd8 || decoded[2] != 0xff {
			return "", fmt.Errorf("JPEG signature is invalid")
		}
	case "image/webp":
		if len(decoded) < 12 || string(decoded[:4]) != "RIFF" || string(decoded[8:12]) != "WEBP" {
			return "", fmt.Errorf("WebP signature is invalid")
		}
	}
	return mediaType, nil
}

func validateSVG(data []byte) error {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	rootSeen := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			if !rootSeen || depth != 0 {
				return fmt.Errorf("SVG document is incomplete")
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("SVG document is invalid")
		}
		switch value := token.(type) {
		case xml.StartElement:
			depth++
			if !rootSeen {
				rootSeen = true
				if !strings.EqualFold(value.Name.Local, "svg") {
					return fmt.Errorf("root element must be svg")
				}
			}
			if strings.EqualFold(value.Name.Local, "script") || strings.EqualFold(value.Name.Local, "foreignObject") {
				return fmt.Errorf("SVG contains a forbidden element")
			}
			for _, attr := range value.Attr {
				name := strings.ToLower(attr.Name.Local)
				if strings.HasPrefix(name, "on") {
					return fmt.Errorf("SVG contains an event handler attribute")
				}
				if isResourceAttribute(name) && !strings.HasPrefix(strings.TrimSpace(attr.Value), "#") {
					return fmt.Errorf("SVG contains an external resource reference")
				}
				if err := validateCSSReferences(attr.Value); err != nil {
					return err
				}
			}
		case xml.EndElement:
			depth--
			if depth < 0 {
				return fmt.Errorf("SVG document is invalid")
			}
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(value)) != "" {
				return fmt.Errorf("SVG contains content outside its root element")
			}
			if err := validateCSSReferences(string(value)); err != nil {
				return err
			}
		case xml.Directive:
			return fmt.Errorf("SVG directives are not allowed")
		case xml.ProcInst:
			return fmt.Errorf("SVG processing instructions are not allowed")
		}
	}
}

func isResourceAttribute(name string) bool {
	switch name {
	case "href", "src", "data", "poster":
		return true
	default:
		return false
	}
}

func validateCSSReferences(value string) error {
	lower := strings.ToLower(value)
	if strings.Contains(lower, "@import") || strings.Contains(lower, "javascript:") || strings.Contains(lower, "data:") {
		return fmt.Errorf("SVG contains an unsafe resource reference")
	}
	for offset := 0; ; {
		index := strings.Index(lower[offset:], "url(")
		if index < 0 {
			return nil
		}
		index += offset
		end := strings.IndexByte(lower[index+4:], ')')
		if end < 0 {
			return fmt.Errorf("SVG contains an invalid CSS resource reference")
		}
		end += index + 4
		reference := strings.TrimSpace(lower[index+4 : end])
		reference = strings.Trim(reference, "\"'")
		if !strings.HasPrefix(reference, "#") {
			return fmt.Errorf("SVG contains an external CSS resource reference")
		}
		offset = end + 1
	}
}
