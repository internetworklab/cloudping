package cli

import (
	"fmt"
	"io"
	"regexp"

	"github.com/internetworklab/cloudping/pkg/taskclient"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

var cloudPingSemverTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
var cloudPingDescribeSuffix = regexp.MustCompile(`-[0-9]+-g[0-9a-fA-F]+$`)

func cloudPingBanner(version *pkgutils.BuildVersion) string {
	if version != nil {
		for _, tag := range version.Tags {
			if cloudPingSemverTag.MatchString(tag) && !cloudPingDescribeSuffix.MatchString(tag) {
				return "CloudPing " + tag
			}
		}
	}
	return "Welcome to CloudPing!"
}

type cliUI struct {
	out    io.Writer
	active bool
}

func (u *cliUI) banner(version *pkgutils.BuildVersion) {
	fmt.Fprintln(u.out, cloudPingBanner(version))
}

func (u *cliUI) start(label string) {
	if u == nil {
		return
	}
	if u.active {
		u.finish("failed")
	}
	fmt.Fprintf(u.out, "%s... ", label)
	u.active = true
}

func (u *cliUI) finish(result string) {
	if u == nil || !u.active {
		return
	}
	fmt.Fprintln(u.out, result)
	u.active = false
}

func (u *cliUI) transportStart(transport taskclient.Transport) {
	if u == nil {
		return
	}
	if transport == taskclient.TransportNDJSON {
		u.start("Opening event stream")
		return
	}
	u.start("Opening data channel")
}

func (u *cliUI) transportReady(taskclient.Transport) {
	u.finish("ok")
}
