package httpapi

import (
	"errors"
	"net/http"
	"slices"

	"github.com/StuHelper/stuhelper-platform/transport"
	resources "github.com/StuHelper/stuhelper-resources"
	"github.com/getkin/kin-openapi/openapi3"
)

func respond(w http.ResponseWriter, r *http.Request, operation *openapi3.Operation, out any) {
	if r.Header.Get("X-StuHelper-Resource-Files") != "1" && operation.OperationID != "setResourceFiles" {
		out = legacyFileView(out)
	}
	if r.Method == http.MethodGet && operation.Responses.Status(http.StatusNotModified) != nil && !containsUnpublished(out) {
		w.Header().Add("Vary", "X-StuHelper-Resource-Files")
		transport.RespondPrivateJSON(w, r, out)
		return
	}
	status := http.StatusOK
	if operation.Responses.Status(http.StatusAccepted) != nil {
		status = http.StatusAccepted
	}
	transport.JSON(w, status, out)
}

// A published item can also carry a private pending proposal for its owner.
// A single such item makes the entire page ineligible for storage.
func containsUnpublished(out any) bool {
	private := func(item resources.Resource) bool {
		return item.Proposal != nil || item.Current == nil || item.State != "published"
	}
	switch value := out.(type) {
	case resources.Resource:
		return private(value)
	case resources.Page:
		return slices.ContainsFunc(value.Items, private)
	default:
		return false
	}
}

func legacyFileView(out any) any {
	first := func(version *resources.Version) *resources.Version {
		if version == nil || len(version.Files) == 0 {
			return version
		}
		copy := *version
		copy.Files = nil
		return &copy
	}
	resource := func(item resources.Resource) resources.Resource {
		item.Current = first(item.Current)
		item.Proposal = first(item.Proposal)
		return item
	}
	switch value := out.(type) {
	case resources.Resource:
		return resource(value)
	case resources.Page:
		value.Items = slices.Clone(value.Items)
		for i, item := range value.Items {
			value.Items[i] = resource(item)
		}
		return value
	case resources.Capabilities:
		value.MaxResourceFiles = 0
		return value
	default:
		return out
	}
}

func failure(w http.ResponseWriter, r *http.Request, e error) {
	status, code := http.StatusServiceUnavailable, resources.ErrUnavailable.Error()
	for _, item := range []struct {
		err    error
		status int
	}{
		{resources.ErrRateLimited, http.StatusTooManyRequests},
		{resources.ErrInput, http.StatusBadRequest},
		{resources.ErrSensitiveContent, http.StatusBadRequest},
		{resources.ErrUnauthenticated, http.StatusUnauthorized},
		{resources.ErrDenied, http.StatusForbidden},
		{resources.ErrNotFound, http.StatusNotFound},
		{resources.ErrConflict, http.StatusConflict},
		{resources.ErrReviewSuperseded, http.StatusConflict},
		{resources.ErrCapacity, http.StatusRequestEntityTooLarge},
	} {
		if errors.Is(e, item.err) {
			status, code = item.status, item.err.Error()
			break
		}
	}
	payload := map[string]any{"code": code}
	var detail *resources.AccessFailure
	if errors.As(e, &detail) {
		payload["access_reason"] = detail.Reason
		if len(detail.Missing) > 0 {
			payload["missing_conditions"] = detail.Missing
		}
		if len(detail.Unavailable) > 0 {
			payload["unavailable_conditions"] = detail.Unavailable
		}
		if detail.RuleVersion != "" {
			payload["rule_version"] = detail.RuleVersion
		}
	}
	var retry interface{ RetryAfterSeconds() int }
	if errors.As(e, &retry) {
		if seconds := retry.RetryAfterSeconds(); seconds > 0 {
			payload["retry_after_seconds"] = seconds
		}
	}
	transport.WriteProblemJSON(w, r, status, payload)
}
