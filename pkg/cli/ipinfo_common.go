package cli

const (
	dn42IPInfoProviderName = "dn42"
	autoProviderName       = "auto"
)

type IPInfoCmd struct {
	Register IPInfoRegisterCmd `cmd:"register" help:"Run and register a software IPInfo provider"`
	Query    IPInfoQueryCmd    `cmd:"query" help:"Query dynamic IPInfo providers through the hub"`
}
