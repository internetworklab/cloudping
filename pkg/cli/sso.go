package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/internetworklab/cloudping/pkg/sso"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type SSOImportCmd struct {
	File    string `name:"file" help:"JSON file containing the desired SSO providers" type:"path" required:"true"`
	Replace bool   `name:"replace" help:"Delete providers absent from the imported file in the same transaction"`

	MongoDBURIFromEnv string `name:"mongodb-uri-from-env" help:"Name of the environment variable containing the MongoDB URI" default:"CLOUDPING_MONGODB_URI"`
	MongoDBDatabase   string `name:"mongodb-database" help:"MongoDB database used for SSO providers" default:"cloudping"`

	SSOProviderConfigKeyFromEnv  string `name:"sso-provider-config-key-from-env" help:"Name of the environment variable containing the SSO provider config encryption key" default:"SSO_PROVIDER_CONFIG_KEY"`
	SSOProviderConfigKeyFromFile string `name:"sso-provider-config-key-from-file" help:"Path to a file containing the SSO provider config encryption key" type:"path"`
}

type SSOCmd struct {
	Import SSOImportCmd `cmd:"import" help:"Import SSO providers into MongoDB without restarting the Hub"`
}

var ssoEnvReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandSSOEnv(value any) (any, error) {
	switch typed := value.(type) {
	case string:
		expanded := typed
		for _, match := range ssoEnvReference.FindAllStringSubmatch(typed, -1) {
			replacement, ok := os.LookupEnv(match[1])
			if !ok || replacement == "" {
				return nil, fmt.Errorf("environment variable %s referenced by SSO import is not set", match[1])
			}
			expanded = strings.ReplaceAll(expanded, match[0], replacement)
		}
		return expanded, nil
	case []any:
		for i, item := range typed {
			expanded, err := expandSSOEnv(item)
			if err != nil {
				return nil, err
			}
			typed[i] = expanded
		}
		return typed, nil
	case map[string]any:
		for key, item := range typed {
			expanded, err := expandSSOEnv(item)
			if err != nil {
				return nil, err
			}
			typed[key] = expanded
		}
		return typed, nil
	default:
		return value, nil
	}
}

func readSSOProviders(reader io.Reader) ([]sso.Provider, error) {
	document, err := readSSOImport(reader)
	if err != nil {
		return nil, err
	}
	if len(document.FieldMappings) != 0 {
		return nil, fmt.Errorf("provider-only SSO reader cannot discard field_mappings")
	}
	return document.Providers, nil
}

func readSSOImport(reader io.Reader) (sso.ImportDocument, error) {
	raw, err := io.ReadAll(io.LimitReader(reader, 8<<20+1))
	if err != nil {
		return sso.ImportDocument{}, err
	}
	if len(raw) > 8<<20 {
		return sso.ImportDocument{}, fmt.Errorf("SSO import file exceeds 8 MiB")
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		return sso.ImportDocument{}, err
	}
	expanded, err := expandSSOEnv(document)
	if err != nil {
		return sso.ImportDocument{}, err
	}
	canonical, err := json.Marshal(expanded)
	if err != nil {
		return sso.ImportDocument{}, err
	}
	return sso.ReadImportJSON(bytes.NewReader(canonical))
}

func loadSSOConfigCipher(envName, filePath string) (*sso.ConfigCipher, error) {
	var raw string
	if envName != "" {
		raw = strings.TrimSpace(os.Getenv(envName))
	}
	if raw == "" && filePath != "" {
		content, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read SSO provider config key: %w", err)
		}
		raw = strings.TrimSpace(string(content))
	}
	if raw == "" {
		return nil, nil
	}
	cipher, err := sso.NewConfigCipher(raw)
	if err != nil {
		return nil, fmt.Errorf("parse SSO provider config key: %w", err)
	}
	return cipher, nil
}

func (hubCmd *HubCmd) getSSOConfigCipher() (*sso.ConfigCipher, error) {
	return loadSSOConfigCipher(hubCmd.SSOProviderConfigKeyFromEnv, hubCmd.SSOProviderConfigKeyFromFile)
}

func (cmd *SSOImportCmd) Run() error {
	if cmd.MongoDBURIFromEnv == "" {
		return fmt.Errorf("--mongodb-uri-from-env must not be empty")
	}
	mongoURI := os.Getenv(cmd.MongoDBURIFromEnv)
	if mongoURI == "" {
		return fmt.Errorf("MongoDB URI is not set in %s", cmd.MongoDBURIFromEnv)
	}
	if cmd.MongoDBDatabase == "" {
		return fmt.Errorf("--mongodb-database must not be empty")
	}
	cipher, err := loadSSOConfigCipher(cmd.SSOProviderConfigKeyFromEnv, cmd.SSOProviderConfigKeyFromFile)
	if err != nil {
		return err
	}
	file, err := os.Open(cmd.File)
	if err != nil {
		return fmt.Errorf("open SSO provider import file: %w", err)
	}
	defer file.Close()
	document, err := readSSOImport(file)
	if err != nil {
		return fmt.Errorf("parse SSO provider import file: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(mongoURI))
	if err != nil {
		return fmt.Errorf("connect MongoDB: %w", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()
		_ = client.Disconnect(closeCtx)
	}()
	if err := client.Ping(ctx, nil); err != nil {
		return fmt.Errorf("ping MongoDB: %w", err)
	}
	store := sso.NewStore(client, cmd.MongoDBDatabase, cipher)
	if err := store.EnsureIndexes(ctx); err != nil {
		return fmt.Errorf("ensure SSO provider indexes: %w", err)
	}
	if err := store.ImportSnapshot(ctx, document, cmd.Replace); err != nil {
		return fmt.Errorf("import SSO providers: %w", err)
	}
	fmt.Printf("Imported %d SSO providers and %d claim mappings (replace=%t). Running Hubs will reload automatically.\n", len(document.Providers), len(document.FieldMappings), cmd.Replace)
	return nil
}
