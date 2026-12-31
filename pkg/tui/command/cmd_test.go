package command

import (
	"net/http"
	"testing"

	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
)

func TestCloudflareAuthenticationResolvesAudienceFromEnvironment(t *testing.T) {
	t.Setenv("TEST_CF_AUDIENCE", "expected-audience")
	cmd := &TUICmd{Authentication: pkgcli.AuthenticationMethodCloudflare, CloudflareAUDEnv: "TEST_CF_AUDIENCE"}
	handler := cmd.authenticationHandler(http.NotFoundHandler())
	middleware, ok := handler.(*pkghandler.WithCloudflareJWTValidate)
	if !ok {
		t.Fatalf("handler type = %T", handler)
	}
	if middleware.CloudflareAUD != "expected-audience" {
		t.Fatalf("Cloudflare AUD = %q", middleware.CloudflareAUD)
	}
}
