package ingress

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"uuid"

	"github.com/open-policy-agent/opa/v1/server/types"
	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
	"github.com/unbasical/kelon/internal/pkg/constants"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
	internalErrors "github.com/unbasical/kelon/internal/pkg/errors"
	"github.com/unbasical/kelon/internal/pkg/opa"
	"github.com/unbasical/kelon/internal/pkg/request"
	"github.com/unbasical/kelon/internal/pkg/server"
)

type decisionContext struct {
	Path           string
	Package        string
	Method         string
	Authentication bool
	Duration       time.Duration
	Error          error
	CorrelationID  string
}

func (i *httpIngress) handleV1DataGet(w http.ResponseWriter, r *http.Request) {
	// Map query parameter "input" to request body
	body := ""
	query := r.URL.Query()
	if keys, ok := query["input"]; ok && len(keys) == 1 {
		// Assign body
		body = keys[0]
		// Remove input query param
		query.Del("input")
		r.URL.RawQuery = query.Encode()
	} else {
		logging.LogForComponent("httpIngress").Warnln("Received GET request without input: " + r.URL.String())
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	builder := strings.Builder{}
	_, _ = builder.WriteString(`{"input":`)
	_, _ = builder.WriteString(body)
	_, _ = builder.WriteRune('}')

	if trans, err := http.NewRequest("POST", r.URL.String(), strings.NewReader(builder.String())); err == nil {
		// Handle request like post
		i.handleV1DataPost(w, trans)
	} else {
		logging.LogForComponent("httpIngress").Fatal("Unable to map GET request to POST: ", err.Error())
	}
}

func (i *httpIngress) handleV1DataPost(w http.ResponseWriter, r *http.Request) {
	// Set start time for request duration
	startTime := time.Now()

	ctx := r.Context()

	// Parses body of request
	requestBody, bodyErr := i.parseRequestBody(r)
	if bodyErr != nil {
		i.handleError(ctx, w, wrapErrorInLoggingContext(bodyErr))
		return
	}

	decision, err := (*i.config.Compiler).Execute(ctx, requestBody)
	duration := time.Since(startTime)

	if err != nil {
		i.handleError(ctx, w, wrapErrorInLoggingContext(err))
		return
	}

	if decision.Allow {
		i.writeAllow(ctx, w, loggingContextFromDecision(decision, duration))
	} else {
		i.writeDeny(ctx, w, loggingContextFromDecision(decision, duration))
	}
}

func (i *httpIngress) parseRequestBody(req *http.Request) (map[string]any, error) {
	requestBody := make(map[string]any)
	if log.GetLevel() == log.DebugLevel {
		logging.LogForComponent("policyCompiler").Debugf("Received request: %+v", req)

		// Log body and decode already logged body
		buf := new(bytes.Buffer)
		if _, parseErr := buf.ReadFrom(req.Body); parseErr != nil {
			return nil, internalErrors.InvalidInput{Cause: parseErr, Msg: "PolicyCompiler: Error while parsing request body!"}
		}

		bodyString := buf.String()
		if bodyString == "" {
			return nil, internalErrors.InvalidInput{Msg: "PolicyCompiler: Request had empty body!"}
		}
		logging.LogForComponent("policyCompiler").Debugf("Request had body: %s", bodyString)
		if marshalErr := json.NewDecoder(strings.NewReader(bodyString)).Decode(&requestBody); marshalErr != nil {
			return nil, internalErrors.InvalidInput{Cause: marshalErr, Msg: "PolicyCompiler: Error while decoding request body!"}
		}
	} else {
		// Decode raw body
		if marshalErr := json.NewDecoder(req.Body).Decode(&requestBody); marshalErr != nil {
			return nil, internalErrors.InvalidInput{Cause: marshalErr, Msg: "PolicyCompiler: Error while decoding request body!"}
		}
	}
	return requestBody, nil
}

func (i *httpIngress) handleError(ctx context.Context, w http.ResponseWriter, loggingInfo *decisionContext) {
	logging.LogForComponent("PolicyCompiler").Errorf("Handle error response: %s", loggingInfo.Error)

	// Write response
	var pathAmbiguousError request.PathAmbiguousError
	var pathNotFoundError request.PathNotFoundError
	var invalidInput internalErrors.InvalidInput
	var invalidRequestTranslation internalErrors.InvalidRequestTranslation
	switch err := errors.Cause(loggingInfo.Error); {
	case errors.As(err, &pathAmbiguousError):
		server.WriteError(w, http.StatusNotFound, types.CodeResourceNotFound, loggingInfo.Error)
	case errors.As(err, &pathNotFoundError):
		server.WriteError(w, http.StatusNotFound, types.CodeResourceNotFound, loggingInfo.Error)
	case errors.As(err, &invalidInput):
		server.WriteError(w, http.StatusBadRequest, types.CodeInvalidParameter, loggingInfo.Error)
	case errors.As(err, &invalidRequestTranslation):
		i.writeDenyError(ctx, w, loggingInfo)
	default:
		server.WriteError(w, http.StatusInternalServerError, types.CodeInternal, loggingInfo.Error)
	}
}

func (i *httpIngress) writeDenyError(ctx context.Context, w http.ResponseWriter, loggingInfo *decisionContext) {
	i.writeDeny(ctx, w, loggingInfo)

	var err internalErrors.InvalidRequestTranslation
	switch {
	case errors.As(loggingInfo.Error, &err):
		for _, e := range err.Causes {
			logging.LogWithCorrelationID(loggingInfo.CorrelationID).Warn(e)
		}
	default:
		logging.LogWithCorrelationID(loggingInfo.CorrelationID).Warn(err.Error())
	}
}

func (i *httpIngress) writeAllow(ctx context.Context, w http.ResponseWriter, loggingInfo *decisionContext) {
	w.WriteHeader(http.StatusOK)

	labels := map[string]string{
		constants.LabelPolicyDecision: "allow",
		constants.LabelRegoPackage:    loggingInfo.Package,
	}

	i.appConf.MetricsProvider.UpdateHistogramMetric(ctx, constants.InstrumentDecisionDuration, loggingInfo.Duration.Milliseconds(), labels)

	logFields := log.Fields{
		logging.LabelPath:     loggingInfo.Path,
		logging.LabelMethod:   loggingInfo.Method,
		logging.LabelDuration: loggingInfo.Duration.String(),
	}

	logging.LogAccessDecision(i.config.AccessDecisionLogLevel, "ALLOW", "policyCompiler", logFields)
}

func (i *httpIngress) writeDeny(ctx context.Context, w http.ResponseWriter, loggingInfo *decisionContext) {
	var reason string
	if !loggingInfo.Authentication {
		reason = "Unauthenticated"
		w.WriteHeader(http.StatusUnauthorized)
	} else {
		reason = "Unauthorized"
		w.WriteHeader(http.StatusForbidden)
	}

	metricLabels := map[string]string{
		constants.LabelPolicyDecision:       "deny",
		constants.LabelPolicyDecisionReason: reason,
		constants.LabelRegoPackage:          loggingInfo.Package,
	}

	i.appConf.MetricsProvider.UpdateHistogramMetric(ctx, constants.InstrumentDecisionDuration, loggingInfo.Duration.Milliseconds(), metricLabels)

	logFields := log.Fields{
		logging.LabelPath:     loggingInfo.Path,
		logging.LabelMethod:   loggingInfo.Method,
		logging.LabelDuration: loggingInfo.Duration.String(),
		logging.LabelReason:   reason,
	}

	if loggingInfo.Error != nil {
		logFields[logging.LabelError] = loggingInfo.Error.Error()
		logFields[logging.LabelCorrelation] = loggingInfo.CorrelationID
	}

	logging.LogAccessDecision(i.config.AccessDecisionLogLevel, "DENY", "policyCompiler", logFields)
}

func loggingContextFromDecision(decision *opa.Decision, duration time.Duration) *decisionContext {
	return &decisionContext{
		Path:           decision.Path,
		Package:        decision.Package,
		Method:         decision.Method,
		Authentication: decision.Verify,
		Duration:       duration,
	}
}

func wrapErrorInLoggingContext(err error) *decisionContext {
	return &decisionContext{
		Error:         err,
		CorrelationID: uuid.New().String(),
	}
}
