package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/unbasical/kelon/configs"
	"github.com/unbasical/kelon/internal/pkg/core"
	"go.yaml.in/yaml/v4"
)

type testConfiguration struct {
	e2eConfig    ContainerConfiguration
	kelonPort    uint32
	envoyPort    uint32
	configPath   string
	policiesPath string
	callOpsPath  string
	requestPath  string
	pathPrefix   string
}

func Test_e2e_kelon(t *testing.T) {
	ctx := context.Background()

	const envoyGrpcPort = 9191

	config := testConfiguration{
		e2eConfig: ContainerConfiguration{
			composeFiles: []string{
				"../../docker-compose.yml",
				"./docker-compose.e2e.yml",
			},
			exposePorts: map[ServiceID][]string{
				ServiceEnvoy: {"8080/tcp"},
			},
			waitStrategies: map[ServiceID]wait.Strategy{
				ServiceEnvoy: wait.ForListeningPort("8080/tcp"),
			},
		},
		kelonPort:    8181,
		envoyPort:    envoyGrpcPort,
		configPath:   "../../examples/docker-compose/config/kelon.yml",
		policiesPath: "../../examples/docker-compose/policies/",
		callOpsPath:  "../../examples/docker-compose/call-operands",
		requestPath:  "./test_config/requests.yml",
		pathPrefix:   "/v1",
	}

	configureExposablePorts(t, &config)

	env := NewTest(ctx, t, "E2E Tests", &config)

	env.startKelon()

	env.waitForKelon()

	env.runTests(ctx)
}

type E2ETestEnvironment struct {
	name         string
	t            *testing.T
	containerEnv *ContainerEnvironment
	kelonPort    uint32
	envoyPort    uint32
	configPath   string
	regoPath     string
	callOpsPath  string
	pathPrefix   string
	requests     []Request
	stopped      chan struct{}
}

func NewTest(ctx context.Context, t *testing.T, name string, config *testConfiguration) *E2ETestEnvironment {
	container := newE2EEnvironment()
	container.Configure(config.e2eConfig)

	t.Cleanup(func() { container.Stop(ctx) })

	if containerErr := container.Start(ctx); containerErr != nil {
		t.Errorf("error starting container environment: %s", containerErr.Error())
		t.FailNow()
	}

	dsPorts := map[ServiceID]string{}
	for service, portMap := range container.exposedPorts {
		if service == ServiceEnvoy {
			continue
		}
		dsPorts[service] = portMap[container.portsToExpose[service][0]]
	}

	return &E2ETestEnvironment{
		name:         name,
		t:            t,
		containerEnv: container,
		kelonPort:    config.kelonPort,
		envoyPort:    config.envoyPort,
		configPath:   modifyDatastoreConfig(ctx, t, container, config.configPath, dsPorts),
		regoPath:     config.policiesPath,
		callOpsPath:  config.callOpsPath,
		pathPrefix:   config.pathPrefix,
		requests:     parseTestData(t, config.requestPath),
	}
}

func (env *E2ETestEnvironment) runTests(ctx context.Context) {
	for _, request := range env.requests {
		env.t.Run(request.Name, func(t *testing.T) {
			host := "localhost"
			port := strconv.Itoa(int(env.kelonPort))
			if request.Service != "" {
				var err error
				host, err = env.containerEnv.Host(ctx, request.Service)
				if err != nil {
					t.Fatalf("%s: unable to get host for service %s: %s", request.Name, request.Service, err.Error())
				}
				ports := env.containerEnv.portsToExpose[request.Service]
				if len(ports) == 0 {
					t.Fatalf("%s: no exposed port configured for service %s", request.Name, request.Service)
				}
				port = env.containerEnv.exposedPorts[request.Service][ports[0]]
			}

			url := fmt.Sprintf(request.URL, host, port)

			//nolint:gosec,gocritic
			req, reqErr := http.NewRequest(strings.ToUpper(request.Method), url, bytes.NewBufferString(request.Body))
			if reqErr != nil {
				t.Errorf("%s: %s - %s", request.Name, url, reqErr.Error())
				t.FailNow()
			}

			req.Header.Set("Content-Type", "application/json")

			for k, v := range request.Headers {
				req.Header.Set(k, v)
			}

			resp, httpErr := http.DefaultClient.Do(req)
			if httpErr != nil {
				t.Errorf("%s: %s - %s", request.Name, url, httpErr.Error())
				t.FailNow()
			}

			_ = resp.Body.Close()

			fmt.Printf("Name: %s - Expect: %d - Got: %d\n", request.Name, request.StatusCode, resp.StatusCode)

			assert.Equal(t, request.StatusCode, resp.StatusCode, "%s: asserting response status code", request.Name)
		})
	}
}

func (env *E2ETestEnvironment) startKelon() {
	env.t.Cleanup(func() {
		env.stopKelon()
	})

	config := core.KelonConfiguration{
		ConfigPath:             &env.configPath,
		RegoDir:                &env.regoPath,
		Port:                   &env.kelonPort,
		OperandDir:             &env.callOpsPath,
		PathPrefix:             &env.pathPrefix,
		AccessDecisionLogLevel: new("ALL"),
		AstSkipUnknown:         new(false),
	}
	if env.envoyPort != 0 {
		config.EnvoyPort = &env.envoyPort
		config.EnvoyDryRun = new(false)
		config.EnvoyReflection = new(true)
	}

	kelon := core.Kelon{}
	kelon.Configure(&config)

	env.stopped = make(chan struct{})
	go func() {
		defer close(env.stopped)
		kelon.Start()
	}()
}

func (env *E2ETestEnvironment) waitForKelon() {
	deadline := time.Now().Add(60 * time.Second)
	healthy := false
	for !healthy && time.Now().Before(deadline) {
		resp, httpErr := http.Get(fmt.Sprintf("http://localhost:%d/ready", env.kelonPort))
		if httpErr == nil {
			if resp.StatusCode == http.StatusOK {
				healthy = true
			}
			_ = resp.Body.Close()
		}
		if !healthy {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !healthy {
		env.t.Fatalf("kelon did not become healthy on port %d", env.kelonPort)
	}

	if env.envoyPort != 0 {
		for time.Now().Before(deadline) {
			conn, dialErr := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", env.envoyPort), time.Second)
			if dialErr == nil {
				_ = conn.Close()
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		env.t.Fatalf("kelon envoy gRPC server did not become reachable on port %d", env.envoyPort)
	}
}

func (env *E2ETestEnvironment) stopKelon() {
	err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
	if err != nil {
		env.t.Fatal(err)
	}
	assert.Eventually(env.t, func() bool {
		resp, err := http.Get(fmt.Sprintf("http://localhost:%d/ready", env.kelonPort))
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	}, 3*time.Second, 50*time.Millisecond)
	select {
	case <-env.stopped:
	case <-time.After(22 * time.Second):
		env.t.Error("shutdown exceeded the remaining pod budget")
	}
}

func parseTestData(t *testing.T, path string) []Request {
	var data []Request
	inputBytes, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("error reading file %s: %s", path, err.Error())
		t.FailNow()
	}

	err = yaml.Unmarshal(inputBytes, &data)
	if err != nil {
		t.Errorf("error parsing file %s: %s", path, err.Error())
		t.FailNow()
	}

	// set default values for each request
	for r := range data {
		data[r].Defaults()
	}

	return data
}

func modifyDatastoreConfig(ctx context.Context, t *testing.T, containerEnv *ContainerEnvironment, path string, ports map[ServiceID]string) string {
	var data configs.ExternalConfig
	inputBytes, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("error reading file %s: %s", path, err.Error())
		t.FailNow()
	}

	err = yaml.Unmarshal(inputBytes, &data)
	if err != nil {
		t.Errorf("error parsing file %s: %s", path, err.Error())
		t.FailNow()
	}

	for ds, port := range ports {
		c, ok := data.Datastores[string(ds)]
		if !ok {
			t.Errorf("error no config for datastore %s in file %s", ds, path)
			t.FailNow()
		}

		host, hErr := containerEnv.Host(ctx, ds)
		if hErr != nil {
			t.Errorf("unable to get container ip")
			t.FailNow()
		}
		c.Connection["host"] = host
		c.Connection["port"] = port
	}

	dir, err := os.MkdirTemp("", "kelon_e2e")
	if err != nil {
		t.Errorf("error creating tmp dir: %s", err.Error())
		t.FailNow()
	}

	fPath := fmt.Sprintf("%s/dsConfig", dir)
	file, err := os.Create(fPath)
	if err != nil {
		t.Errorf("error creating file %s: %s", fPath, err.Error())
		t.FailNow()
	}

	defer func(closer io.Closer) { _ = closer.Close() }(file)

	out, err := yaml.Marshal(data)
	if err != nil {
		t.Errorf("error serializing config: %s", err.Error())
		t.FailNow()
	}

	_, err = file.Write(out)
	if err != nil {
		t.Errorf("error writing to file %s: %s", fPath, err.Error())
		t.FailNow()
	}

	return fPath
}

func configureExposablePorts(t *testing.T, config *testConfiguration) {
	var data configs.ExternalConfig
	inputBytes, err := os.ReadFile(config.configPath)
	if err != nil {
		t.Errorf("error reading file %s: %s", config.configPath, err.Error())
		t.FailNow()
	}

	err = yaml.Unmarshal(inputBytes, &data)
	if err != nil {
		t.Errorf("error parsing file %s: %s", config.configPath, err.Error())
		t.FailNow()
	}

	for serivce, ds := range data.Datastores {
		id, idErr := serviceFromString(serivce)
		if idErr != nil {
			t.Errorf("error extracting ports from config: %s", idErr.Error())
			t.FailNow()
		}

		config.e2eConfig.exposePorts[id] = []string{ds.Connection["port"]}
	}
}
