package nodereg

import "testing"

func TestTLSConfigUsesSystemStoreAndExplicitInsecure(t *testing.T) {
	agent := &NodeRegistrationAgent{}
	config, err := agent.getTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.RootCAs == nil {
		t.Fatal("system CA store was not loaded")
	}
	if config.InsecureSkipVerify {
		t.Fatal("TLS verification is disabled by default")
	}
	agent.InsecureSkipVerify = true
	config, err = agent.getTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !config.InsecureSkipVerify {
		t.Fatal("explicit insecure test mode was not applied")
	}
}
