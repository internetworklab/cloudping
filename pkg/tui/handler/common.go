package handler

import (
	"fmt"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"net/http"
	"strings"
)

func writeErrorResponse(w http.ResponseWriter, message string, statusCode int) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(statusCode)
	_, _ = fmt.Fprintln(w, pkgutils.SanitizePlainText(strings.TrimSpace(message)))
}
