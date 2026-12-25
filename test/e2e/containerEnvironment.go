package e2e

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/testcontainers/testcontainers-go/modules/compose"
	"github.com/testcontainers/testcontainers-go/wait"
)

// ServiceID represents a service (container) required by the E2E tests
type ServiceID string

const (
	// ServicePostgreSQL represents a PostgreSQL instance
	ServicePostgreSQL ServiceID = "pg"
	// ServiceMySQL represents a MySQL instance
	ServiceMySQL ServiceID = "mysql"
	// ServiceMongoDB represents a MongoDB instance
	ServiceMongoDB ServiceID = "mongo"
	// ServiceEnvoy represents an Envoy proxy instance
	ServiceEnvoy ServiceID = "envoy"
)

// serviceFromString checks the provided string is a known ServiceID
func serviceFromString(value string) (ServiceID, error) {
	switch value {
	case string(ServiceMongoDB):
		return ServiceMongoDB, nil
	case string(ServiceMySQL):
		return ServiceMySQL, nil
	case string(ServicePostgreSQL):
		return ServicePostgreSQL, nil
	case string(ServiceEnvoy):
		return ServiceEnvoy, nil
	default:
		return "", errors.Errorf("unknown service %s", value)
	}
}

// composeService returns the name of the service in the docker-compose file
func (s ServiceID) composeService() string {
	if s == ServicePostgreSQL {
		return "postgres"
	}

	return string(s)
}

// ContainerConfiguration configures e.g. compose files, wait strategies and ports for the containers
type ContainerConfiguration struct {
	composeFiles   []string
	waitStrategies map[ServiceID]wait.Strategy
	exposePorts    map[ServiceID][]string
}

// ContainerEnvironment handles the container lifecycle for the E2E tests
type ContainerEnvironment struct {
	configured     bool
	running        bool
	stack          *compose.DockerCompose
	composeFiles   []string
	waitStrategies map[ServiceID]wait.Strategy
	portsToExpose  map[ServiceID][]string
	exposedPorts   map[ServiceID]map[string]string
}

func newE2EEnvironment() *ContainerEnvironment {
	return &ContainerEnvironment{
		configured:     false,
		running:        false,
		composeFiles:   []string{},
		waitStrategies: map[ServiceID]wait.Strategy{},
		portsToExpose:  map[ServiceID][]string{},
		exposedPorts:   map[ServiceID]map[string]string{},
	}
}

// Configure the environment but does not start it yet
func (env *ContainerEnvironment) Configure(config ContainerConfiguration) {
	env.composeFiles = config.composeFiles
	env.waitStrategies = config.waitStrategies
	env.portsToExpose = config.exposePorts

	env.configured = true
}

// Start starts every service with ports to expose from the compose files and waits for them to be up
func (env *ContainerEnvironment) Start(ctx context.Context) error {
	if env.running {
		return nil
	}

	if !env.configured {
		return errors.Errorf("environment not configured")
	}

	stack, err := compose.NewDockerComposeWith(compose.WithStackFiles(env.composeFiles...))
	if err != nil {
		return err
	}

	for service, strategy := range env.waitStrategies {
		stack.WaitForService(service.composeService(), strategy)
	}

	services := make([]string, 0, len(env.portsToExpose))
	for service := range env.portsToExpose {
		services = append(services, service.composeService())
	}

	// Mark as running before Up, so Stop also tears down a partially started stack
	env.stack = stack
	env.running = true

	if err := stack.Up(ctx, compose.RunServices(services...)); err != nil {
		return err
	}

	for service, ports := range env.portsToExpose {
		for _, p := range ports {
			mapped, pErr := env.Port(ctx, service, p)
			if pErr != nil {
				return pErr
			}

			if toExpose, ok := env.exposedPorts[service]; ok {
				toExpose[p] = mapped
			} else {
				env.exposedPorts[service] = map[string]string{
					p: mapped,
				}
			}
		}
	}

	return nil
}

// Stop will tear down the compose stack including its volumes
func (env *ContainerEnvironment) Stop(ctx context.Context) {
	if env.running {
		_ = env.stack.Down(ctx, compose.RemoveOrphans(true), compose.RemoveVolumes(true))
		_ = env.stack.Close()

		env.running = false
	}
}

// Host tries to get host where the container port is exposed
func (env *ContainerEnvironment) Host(ctx context.Context, service ServiceID) (string, error) {
	c, err := env.stack.ServiceContainer(ctx, service.composeService())
	if err != nil {
		return "", errors.Wrapf(err, "unable to find service [%s]", service)
	}

	return c.Host(ctx)
}

// Port tries get externally mapped port for a container port
func (env *ContainerEnvironment) Port(ctx context.Context, service ServiceID, port string) (string, error) {
	c, err := env.stack.ServiceContainer(ctx, service.composeService())
	if err != nil {
		return "", errors.Wrapf(err, "unable to find service [%s]", service)
	}

	p, err := c.MappedPort(ctx, port)
	if err != nil {
		return "", err
	}

	return strings.Split(p.String(), "/")[0], nil
}
