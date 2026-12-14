package obs

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

// ResourceOptions name the process for every signal.
type ResourceOptions struct {
	Service     string // service.name, overridden by OTEL_SERVICE_NAME
	Version     string // service.version
	Environment string // deployment.environment.name; omitted when empty
}

// NewResource describes this process: the SDK and host attributes, then service.name,
// service.version and deployment.environment.name from o, then OTEL_RESOURCE_ATTRIBUTES and
// OTEL_SERVICE_NAME. Later sources win, so the standard variables override the built-in names.
// A malformed OTEL_RESOURCE_ATTRIBUTES is an error, not a silent partial resource.
func NewResource(ctx context.Context, o ResourceOptions) (*resource.Resource, error) {
	attrs := []attribute.KeyValue{semconv.ServiceName(o.Service), semconv.ServiceVersion(o.Version)}
	if o.Environment != "" {
		attrs = append(attrs, semconv.DeploymentEnvironmentNameKey.String(o.Environment))
	}
	res, err := resource.New(ctx,
		resource.WithSchemaURL(semconv.SchemaURL),
		resource.WithTelemetrySDK(),
		resource.WithHost(),
		resource.WithAttributes(attrs...),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, fmt.Errorf("telemetry resource (check OTEL_RESOURCE_ATTRIBUTES): %w", err)
	}
	return res, nil
}

// Identity returns the service name, version and environment a resource carries, for the
// fields every log record repeats. Logs and telemetry then name the process the same way.
func Identity(res *resource.Resource) (service, version, environment string) {
	get := func(k attribute.Key) string {
		v, _ := res.Set().Value(k)
		return v.AsString()
	}
	return get(semconv.ServiceNameKey), get(semconv.ServiceVersionKey), get(semconv.DeploymentEnvironmentNameKey)
}
