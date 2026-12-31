package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	pkgtable "github.com/internetworklab/cloudping/pkg/table"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type VersionCMD struct{}

func (v *VersionCMD) Run(globalCtx *CLICtx) error {
	w := globalCtx.ResponseWriter
	gctx := globalCtx.GlobalSharedContext

	if gctx == nil || gctx.BuildVersion == nil {
		err := errors.New("Internal error, GlobalSharedContext is not provided")
		writeErrorResponse(w, err.Error(), http.StatusInternalServerError)
		return err
	}

	// Serialize BuildVersion to JSON, then re-parse as a dictionary
	jsonBytes, _ := json.Marshal(gctx.BuildVersion)
	var versionMap map[string]any
	json.Unmarshal(jsonBytes, &versionMap)

	// Build table with one (key, value) pair per row
	tbl := &pkgtable.Table{}
	for k, v := range versionMap {
		tbl.Rows = append(tbl.Rows, pkgtable.Row{Cells: []string{k, fmt.Sprintf("%v", v)}})
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	const defaultColGap int = 2
	_, _ = fmt.Fprint(w, pkgutils.SanitizePlainText(tbl.GetHumanReadableText(defaultColGap, 0, 0)))

	return nil
}
