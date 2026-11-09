package control

import (
	"fmt"
	"os"
	"strings"
)

type Config struct {
	DatabaseURL, TemporalAddress, Namespace, APIKey, ControlToken, ExecutorControlToken    string
	S3Endpoint, AWSEndpoint, Region, S3AccessKey, S3SecretKey, Bucket, QueueName, TenantID string
	DiscoveryToken                                                                         string
	A2AControlToken                                                                        string
	RegistryAllowedOrigins                                                                 []string
}

func Env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func LoadConfig() (Config, error) {
	c := Config{
		DatabaseURL: os.Getenv("DATABASE_URL"), TemporalAddress: Env("TEMPORAL_ADDRESS", "temporal:7233"),
		Namespace: Env("TEMPORAL_NAMESPACE", "default"), APIKey: os.Getenv("ORCH_API_KEY"),
		ControlToken: os.Getenv("CONTROL_TOKEN"), ExecutorControlToken: os.Getenv("EXECUTOR_CONTROL_TOKEN"),
		S3Endpoint: Env("S3_ENDPOINT", "http://object-store:9000"), AWSEndpoint: Env("AWS_ENDPOINT_URL", "http://aws:5000"),
		Region: Env("AWS_REGION", "us-east-1"), S3AccessKey: os.Getenv("S3_ACCESS_KEY"), S3SecretKey: os.Getenv("S3_SECRET_KEY"),
		Bucket: Env("ARTIFACT_BUCKET", "orchestrator-artifacts"), QueueName: Env("EVENT_QUEUE", "orchestrator-events"),
		TenantID:               "local-team",
		DiscoveryToken:         os.Getenv("DISCOVERY_TOKEN"),
		A2AControlToken:        os.Getenv("A2A_CONTROL_TOKEN"),
		RegistryAllowedOrigins: strings.Split(Env("REGISTRY_ALLOWED_ORIGINS", "http://fixture-mcp:8090,http://fixture-a2a:8090"), ","),
	}
	if c.DatabaseURL == "" || len(c.APIKey) < 24 || len(c.ControlToken) < 24 || len(c.ExecutorControlToken) < 24 || c.S3AccessKey == "" || c.S3SecretKey == "" {
		return c, fmt.Errorf("missing configuration; run scripts/dev-env.py and use Docker Compose")
	}
	if c.APIKey == c.ControlToken || c.APIKey == c.ExecutorControlToken || c.ControlToken == c.ExecutorControlToken {
		return c, fmt.Errorf("service identities must have distinct credentials")
	}
	if len(c.DiscoveryToken) < 24 || c.DiscoveryToken == c.APIKey || c.DiscoveryToken == c.ControlToken || c.DiscoveryToken == c.ExecutorControlToken {
		return c, fmt.Errorf("DISCOVERY_TOKEN must be a distinct credential; run scripts/dev-env.py")
	}
	if len(c.A2AControlToken) < 24 || c.A2AControlToken == c.APIKey || c.A2AControlToken == c.ControlToken || c.A2AControlToken == c.ExecutorControlToken || c.A2AControlToken == c.DiscoveryToken {
		return c, fmt.Errorf("A2A_CONTROL_TOKEN must be a distinct credential; run scripts/dev-env.py")
	}
	return c, nil
}
