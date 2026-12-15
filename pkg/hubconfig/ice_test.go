package hubconfig

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeICEConfigMDNCompatibility(t *testing.T) {
	config, err := DecodeICEConfig([]byte(`{
		"server":[{"urls":"stun:stun.example.com:3478"}],
		"client":[{"urls":["turn:turn.example.com:3478?transport=udp","turn:turn.example.com:3478?transport=tcp"],"username":"user","credential":"secret","origins":["https://app.example.com"]}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Server) != 1 || config.Server[0].CredentialType != CredentialTypePassword {
		t.Fatalf("server defaults = %+v", config.Server)
	}
	if len(config.Client[0].URLs) != 2 || config.Client[0].Origins[0] != "https://app.example.com:443" {
		t.Fatalf("client normalization = %+v", config.Client[0])
	}
	public := config.Client[0].Public()
	encoded, _ := json.Marshal(public)
	if strings.Contains(string(encoded), "origins") || public.CredentialType != CredentialTypePassword {
		t.Fatalf("public DTO leaked origin rules or lost credential type: %s", encoded)
	}
}

func TestDecodeICEConfigRejectsInvalidContracts(t *testing.T) {
	tests := []struct {
		name string
		json string
	}{
		{"missing urls", `{"client":[{"username":"u"}]}`},
		{"empty urls", `{"client":[{"urls":[]}]}`},
		{"oauth", `{"client":[{"urls":"stun:example.com","credentialType":"oauth"}]}`},
		{"turn missing credential", `{"client":[{"urls":"turn:example.com:3478","username":"u"}]}`},
		{"turn missing username", `{"client":[{"urls":"turn:example.com:3478","credential":"s"}]}`},
		{"server origins", `{"server":[{"urls":"stun:example.com","origins":["https://app.example.com"]}]}`},
		{"URL userinfo", `{"client":[{"urls":"turn:user:secret@example.com:3478","username":"u","credential":"s"}]}`},
		{"unknown scheme", `{"client":[{"urls":"https://example.com"}]}`},
		{"unknown field", `{"client":[{"urls":"stun:example.com","credential_type":"password"}]}`},
		{"multiple documents", `{} {}`},
		{"invalid origin path", `{"client":[{"urls":"stun:example.com","origins":["https://example.com/path"]}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := DecodeICEConfig([]byte(tt.json)); err == nil {
				t.Fatal("invalid ICE config accepted")
			}
		})
	}
}

func TestParseOriginCanonicalTriple(t *testing.T) {
	tests := map[string]string{
		"https://Example.COM":            "https://example.com:443",
		"HTTPS://example.com":            "https://example.com:443",
		"http://example.com:80":          "http://example.com:80",
		"https://example.com:8443":       "https://example.com:8443",
		"http://example.com.:8080":       "http://example.com:8080",
		"https://[2001:0db8:0:0::1]":     "https://[2001:db8::1]:443",
		"https://例子.测试":                  "https://xn--fsqu00a.xn--0zwm56d:443",
		"https://[::ffff:192.0.2.1]:443": "https://192.0.2.1:443",
	}
	for input, want := range tests {
		origin, err := ParseOrigin(input)
		if err != nil {
			t.Errorf("ParseOrigin(%q): %v", input, err)
			continue
		}
		if got := origin.CanonicalString(); got != want {
			t.Errorf("ParseOrigin(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestParseOriginRejectsNonOrigins(t *testing.T) {
	for _, input := range []string{
		"", "null", "https://example.com/", "https://example.com/path", "https://example.com?x=1",
		"https://example.com#fragment", "ftp://example.com", "https://user@example.com", "https://example.com:0",
		"https://example.com:99999", "https://example.com https://other.com", "https://example.com,", " https://example.com",
	} {
		if _, err := ParseOrigin(input); err == nil {
			t.Errorf("invalid origin accepted: %q", input)
		}
	}
}

func TestFilterClientICEServersByOrigin(t *testing.T) {
	config, err := NormalizeICEConfig(ICEConfig{Client: []ICEServer{
		{URLs: []string{"stun:global.example.com"}},
		{URLs: []string{"stun:secure.example.com"}, Origins: []string{"https://app.example.com"}},
		{URLs: []string{"stun:alternate.example.com"}, Origins: []string{"https://app.example.com:8443"}},
		{URLs: []string{"stun:http.example.com"}, Origins: []string{"http://app.example.com"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	origin, _ := ParseOrigin("https://app.example.com:443")
	filtered, err := FilterClientICEServers(config.Client, &origin)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 2 || filtered[0].URLs[0] != "stun:global.example.com" || filtered[1].URLs[0] != "stun:secure.example.com" {
		t.Fatalf("HTTPS origin received %+v", filtered)
	}
	withoutOrigin, err := FilterClientICEServers(config.Client, nil)
	if err != nil || len(withoutOrigin) != 1 || withoutOrigin[0].URLs[0] != "stun:global.example.com" {
		t.Fatalf("missing/null origin received %+v, %v", withoutOrigin, err)
	}
	wrongPort, _ := ParseOrigin("https://app.example.com:444")
	filtered, _ = FilterClientICEServers(config.Client, &wrongPort)
	if len(filtered) != 1 {
		t.Fatalf("different explicit port matched scoped entry: %+v", filtered)
	}
	filtered[0].URLs[0] = "mutated"
	if config.Client[0].URLs[0] == "mutated" {
		t.Fatal("filter result aliases stored configuration")
	}
}

func TestICEConfigLimits(t *testing.T) {
	tooMany := ICEConfig{Client: make([]ICEServer, MaxICEServersPerSide+1)}
	if _, err := NormalizeICEConfig(tooMany); err == nil {
		t.Fatal("unbounded server list accepted")
	}
	server := ICEServer{URLs: make([]string, MaxURLsPerServer+1)}
	if _, err := NormalizeICEConfig(ICEConfig{Client: []ICEServer{server}}); err == nil {
		t.Fatal("unbounded URL list accepted")
	}
	server = ICEServer{URLs: []string{"stun:example.com"}, Origins: make([]string, MaxOriginsPerServer+1)}
	if _, err := NormalizeICEConfig(ICEConfig{Client: []ICEServer{server}}); err == nil {
		t.Fatal("unbounded origin list accepted")
	}
}

func TestICEConfigPriorityUsesStableAscendingOrder(t *testing.T) {
	config, err := NormalizeICEConfig(ICEConfig{Client: []ICEServer{
		{URLs: []string{"turn:fallback.example.com:3478"}, Username: "user", Credential: "secret", Priority: 200},
		{URLs: []string{"stun:first.example.com:3478"}, Priority: 10},
		{URLs: []string{"stun:second.example.com:3478"}, Priority: 10},
		{URLs: []string{"stun:default.example.com:3478"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"stun:first.example.com:3478", "stun:second.example.com:3478", "stun:default.example.com:3478", "turn:fallback.example.com:3478"}
	if len(config.Client) != len(want) {
		t.Fatalf("client entries = %+v", config.Client)
	}
	for index, expected := range want {
		if config.Client[index].URLs[0] != expected {
			t.Errorf("entry %d = %q, want %q", index, config.Client[index].URLs[0], expected)
		}
	}
	if config.Client[0].Priority != 10 || config.Client[2].Priority != 100 || config.Client[3].Priority != 200 {
		t.Fatalf("priorities were not normalized: %+v", config.Client)
	}
	config, err = NormalizeICEConfig(ICEConfig{Client: []ICEServer{{URLs: []string{"stun:example.com"}, Priority: 65536}}})
	if err == nil {
		t.Fatal("out-of-range priority accepted")
	}
}
