package handler

import (
	"log"
	"net/http"

	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func WithLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		realIp := pkgutils.GetRemoteAddr(r)
		// Request queries may contain OAuth authorization codes, state, or other credentials.
		uri := r.URL.Path

		ctx := r.Context()

		subj := ""
		if subjAny := ctx.Value(pkgutils.CtxKeySubjectId); subjAny != nil {
			subj = subjAny.(string)
		}

		sessId := ""
		if sessIdAny := ctx.Value(pkgutils.CtxKeySessionId); sessIdAny != nil {
			sessId = sessIdAny.(string)
		}

		username := ""
		if usernameAny := ctx.Value(pkgutils.CtxKeyUsername); usernameAny != nil {
			username = usernameAny.(string)
		}

		log.Printf("request realIp: %s, uri: %q, subj: %q, sessId: %q, username: %q", realIp, uri, subj, sessId, username)

		next.ServeHTTP(w, r)
	})
}
