package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"github.com/unbasical/kelon/internal/pkg/constants"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
	"github.com/unbasical/kelon/internal/pkg/telemetry"
)

// HTTPServer serves a handler on an address in the background and shuts it down gracefully.
type HTTPServer struct {
	name   string
	server *http.Server
}

// NewHTTPServer creates an HTTPServer named name, which serves handler on addr ([host]:port).
func NewHTTPServer(name, addr string, handler http.Handler) *HTTPServer {
	return &HTTPServer{
		name: name,
		server: &http.Server{
			Handler:      handler,
			Addr:         addr,
			ReadTimeout:  10 * time.Second,
			WriteTimeout: 10 * time.Second,
		},
	}
}

// Start listens on the server's address and serves requests in the background.
// It returns an error if it is unable to listen, i.e. because the address is in use.
func (s *HTTPServer) Start() error {
	listener, err := net.Listen("tcp", s.server.Addr)
	if err != nil {
		return errors.Wrapf(err, "%s: Unable to listen on %s", s.name, s.server.Addr)
	}

	logging.LogForComponent(s.name).Infof("Starting server at: http://%s", listener.Addr())
	go func() {
		if err := s.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.LogForComponent(s.name).WithError(err).Error("Server stopped")
		}
	}()
	return nil
}

// Stop shuts the server down gracefully within deadline.
func (s *HTTPServer) Stop(deadline time.Duration) error {
	logging.LogForComponent(s.name).Infof("Stopping server at: %s", s.server.Addr)

	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()

	s.server.SetKeepAlivesEnabled(false)
	if err := s.server.Shutdown(ctx); err != nil {
		return errors.Wrapf(err, "%s: Error while shutting down server", s.name)
	}
	logging.LogForComponent(s.name).Info("Server shutdown completed")
	return nil
}

// Instrument wraps handler with metrics and a tracing span named after endpoint, and logs each request on DEBUG level.
func Instrument(ctx context.Context, handler http.Handler, endpoint string, metrics telemetry.MetricsProvider, tracer telemetry.TraceProvider) http.Handler {
	if logrus.IsLevelEnabled(logrus.DebugLevel) {
		handler = loggingMiddleware(handler)
	}
	handler = metrics.WrapHTTPHandler(ctx, handler)
	return tracer.WrapHTTPHandler(ctx, handler, endpoint)
}

// loggingMiddleware wraps the provided http.Handler with basic logging containing in addition to url and method
// the request header, response status and the handling duration
func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		pw := telemetry.NewPassThroughResponseWriter(w)
		next.ServeHTTP(pw, r)

		duration := time.Since(start)
		logging.LogForComponent("httpServer").
			WithField("method", r.Method).
			WithField("url", r.URL.Path).
			WithField("headers", r.Header).
			WithField("status", pw.StatusCode()).
			WithField("duration", duration.String()).
			Debug("Request processed")
	})
}

// ValidatePathPrefix checks that the path prefix can be part of the router's patterns, which panics on invalid ones.
func ValidatePathPrefix(pathPrefix string) error {
	if pathPrefix != "" && !strings.HasPrefix(pathPrefix, "/") {
		return errors.Errorf("path prefix must start with '/', got %q", pathPrefix)
	}
	if strings.ContainsAny(pathPrefix, "{} \t\n") {
		return errors.Errorf("path prefix must not contain whitespace, '{' or '}', got %q", pathPrefix)
	}
	return nil
}

// Path joins pathPrefix and path. A trailing slash of pathPrefix is ignored.
func Path(pathPrefix, path string) string {
	return strings.TrimRight(pathPrefix, "/") + path
}

// MethodNotAllowed responds with 405 and the allowed methods.
func MethodNotAllowed(allowed ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

// RequireID responds with 404 if the request's path ends with a slash instead of an ID, because the {id...} wildcard
// also matches an empty ID.
func RequireID(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue(constants.URLParamID) == "" {
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	}
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// WriteError writes err as OPA error response.
func WriteError(w http.ResponseWriter, status int, code string, err error) {
	var resp apiError
	resp.Code = code
	if err != nil {
		resp.Message = errors.Cause(err).Error()
	}
	WriteJSON(w, status, resp)
}

// WriteJSON writes x as JSON response.
func WriteJSON(w http.ResponseWriter, status int, x any) {
	bs, _ := json.Marshal(x)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(bs); err != nil {
		logging.LogForComponent("httpServer").Fatalln("Unable to send response!")
	}
}
