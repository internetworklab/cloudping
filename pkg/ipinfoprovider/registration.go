package ipinfoprovider

import (
	"fmt"

	"github.com/internetworklab/cloudping/pkg/nodereg"
)

// New initializes the shared outbound control client as an IPInfo Provider.
// The lookup handler is an interface, so a process, function or other compatible
// software component can serve queries without becoming a probe Agent.
func New(registration *nodereg.NodeRegistrationAgent) (*nodereg.NodeRegistrationAgent, error) {
	if registration == nil {
		return nil, fmt.Errorf("IPInfo registration is required")
	}
	if registration.IPInfoHandler == nil {
		return nil, fmt.Errorf("IPInfo lookup handler is required")
	}
	if registration.ProviderName == "" {
		registration.ProviderName = "auto"
	}
	if err := registration.Init(); err != nil {
		return nil, err
	}
	return registration, nil
}
