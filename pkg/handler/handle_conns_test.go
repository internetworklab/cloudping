package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/safemap"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func TestConnsHandlerFiltersEphemeralAgentsByOwner(t *testing.T) {
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	registry.OpenConnection("resident")
	if err := registry.Register("resident", nodereg.RegisterPayload{NodeName: "resident"}, nil); err != nil {
		t.Fatal(err)
	}
	registry.OpenConnection("dynamic")
	if err := registry.Register("dynamic", nodereg.RegisterPayload{NodeName: "cli-dynamic", Ephemeral: true}, &jwt.RegisteredClaims{Subject: "owner"}); err != nil {
		t.Fatal(err)
	}
	handler := NewConnsHandler(registry, false)
	request := httptest.NewRequest("GET", "/conns", nil)
	request = request.WithContext(context.WithValue(request.Context(), pkgutils.CtxKeySubjectId, "other"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var nodes map[string]*nodereg.ConnRegistryData
	if err := json.NewDecoder(response.Body).Decode(&nodes); err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes["resident"] == nil || nodes["dynamic"] != nil {
		t.Fatalf("other owner received ephemeral registry entries: %+v", nodes)
	}

	request = httptest.NewRequest("GET", "/conns", nil)
	request = request.WithContext(context.WithValue(request.Context(), pkgutils.CtxKeySubjectId, "owner"))
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	nodes = nil
	if err := json.NewDecoder(response.Body).Decode(&nodes); err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes["dynamic"] == nil {
		t.Fatalf("owner cannot see own ephemeral registry entry: %+v", nodes)
	}
}
