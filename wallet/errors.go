package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
)

// Stable error codes from wallet-external.v1.yaml / W5 §2.2.
const (
	CodeProjectAuthRequired             = "PROJECT_AUTH_REQUIRED"
	CodePlatformSponsorshipRequired     = "PLATFORM_SPONSORSHIP_REQUIRED"
	CodeWhitelistDenied                 = "WHITELIST_DENIED"
	CodeTokenNotAllowed                 = "TOKEN_NOT_ALLOWED"
	CodeNotFound                        = "NOT_FOUND"
	CodeInvalidRequest                  = "INVALID_REQUEST"
	CodeDeploymentGasPolicyConflict     = "DEPLOYMENT_GAS_POLICY_CONFLICT"
	CodeWalletNotReady                  = "WALLET_NOT_READY"
	CodeWalletAlreadyDeployed           = "WALLET_ALREADY_DEPLOYED"
	CodeDeploymentInProgress            = "DEPLOYMENT_IN_PROGRESS"
	CodeIdempotencyKeyConflicts         = "IDEMPOTENCY_KEY_CONFLICTS"
	CodeInsufficientGasBalance          = "INSUFFICIENT_GAS_BALANCE"
	CodeDeploymentRejected              = "DEPLOYMENT_REJECTED"
	CodeInsufficientBalance             = "INSUFFICIENT_BALANCE"
	CodeDeploymentEstimateUnavailable   = "DEPLOYMENT_ESTIMATE_UNAVAILABLE"
	CodeDeploymentSubmissionUnavailable = "DEPLOYMENT_SUBMISSION_UNAVAILABLE"
	CodeInternalError                   = "INTERNAL_ERROR"
	CodeNotImplemented                  = "NOT_IMPLEMENTED"
	CodeSetupInProgress                 = "SETUP_IN_PROGRESS"
	CodeFundRequired                    = "FUND_REQUIRED"
	CodeLegacyPaymentForbidden          = "LEGACY_PAYMENT_FORBIDDEN"
)

// Sentinel errors for local validation (before HTTP).
var (
	ErrMissingAPIKey         = errors.New("wallet: API key is required")
	ErrMissingBaseURL        = errors.New("wallet: base URL is required")
	ErrInvalidBaseURL        = errors.New("wallet: base URL must be an absolute http(s) URL without a query string")
	ErrInsecureBaseURL       = errors.New("wallet: base URL must use https (or AllowHTTPLocalhost for loopback http)")
	ErrRedirectNotAllowed    = errors.New("wallet: HTTP redirect is not allowed")
	ErrMissingIdempotencyKey = errors.New("wallet: Idempotency-Key is required")
	ErrMissingWalletID       = errors.New("wallet: wallet id is required")
	ErrWaitTimeout           = errors.New("wallet: wait for deployment timed out")
	// ErrRequestTimeout is a per-request HTTP timeout (client Timeout or
	// equivalent). Callers may retry write ops with the same idempotency key.
	ErrRequestTimeout = errors.New("wallet: request timed out")
)

// APIError is a Wallet Service HTTP error body.
type APIError struct {
	Status       int
	ErrorCode    string
	ErrorMessage string
	// Quote is set when ErrorCode is INSUFFICIENT_GAS_BALANCE.
	Quote *DeploymentQuote
	// Deployment is set when details carry an AccountFundedDeployment projection
	// (e.g. DEPLOYMENT_SUBMISSION_UNAVAILABLE / DEPLOYMENT_REJECTED).
	Deployment *AccountFundedDeployment
	// Details holds raw JSON details when not decoded into Quote/Deployment.
	Details json.RawMessage
	Body    []byte
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.ErrorCode != "" && e.ErrorMessage != "" {
		return fmt.Sprintf("wallet: HTTP %d %s: %s", e.Status, e.ErrorCode, e.ErrorMessage)
	}
	if e.ErrorMessage != "" {
		return fmt.Sprintf("wallet: HTTP %d: %s", e.Status, e.ErrorMessage)
	}
	return fmt.Sprintf("wallet: HTTP %d", e.Status)
}

// IsRetryable reports whether the caller may safely retry with the same
// idempotency key (or re-query) after backoff. Aligned with TS isRetryable.
//
// Retryable: 503 estimate/submit unavailable, 5xx, ErrWaitTimeout,
// ErrRequestTimeout / transport deadlines. Not retryable: context.Canceled
// (caller abort) and 4xx business codes.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var api *APIError
	if errors.As(err, &api) {
		switch api.ErrorCode {
		case CodeDeploymentEstimateUnavailable, CodeDeploymentSubmissionUnavailable, CodeInternalError:
			return true
		}
		if api.Status >= 500 {
			return true
		}
		return false
	}
	if errors.Is(err, ErrWaitTimeout) || errors.Is(err, ErrRequestTimeout) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return false
}

// IsInsufficientGasBalance reports 422 INSUFFICIENT_GAS_BALANCE.
func IsInsufficientGasBalance(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.ErrorCode == CodeInsufficientGasBalance
	}
	return false
}

// IsDeploymentInProgress reports 409 DEPLOYMENT_IN_PROGRESS (active deploy UserOp).
// Callers should replay DeployWallet with the original idempotency key, then wait —
// not open a new quote/deploy cycle.
func IsDeploymentInProgress(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.ErrorCode == CodeDeploymentInProgress
	}
	return false
}

// IsWalletAlreadyDeployed reports 409 WALLET_ALREADY_DEPLOYED.
// Re-fetch the wallet; if deployment_status is DEPLOYED, continue without a new deploy.
func IsWalletAlreadyDeployed(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.ErrorCode == CodeWalletAlreadyDeployed
	}
	return false
}

// IsSubmissionUnknown reports that bundler acceptance was unconfirmed.
// Prefer continuing WaitForDeployment / re-query; do not open a new deploy.
func IsSubmissionUnknown(err error) bool {
	var api *APIError
	if errors.As(err, &api) && api.Deployment != nil {
		return api.Deployment.SubmissionUnknown
	}
	return false
}

// IsFundRequired reports 422 FUND_REQUIRED (Kernel needs USDT / BOT gas).
func IsFundRequired(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.ErrorCode == CodeFundRequired
	}
	return false
}

// IsLegacyPaymentForbidden reports LEGACY_PAYMENT_FORBIDDEN under AGENT_AUTH_REQUIRED.
func IsLegacyPaymentForbidden(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.ErrorCode == CodeLegacyPaymentForbidden
	}
	return false
}

func decodeAPIError(status int, raw []byte) *APIError {
	api := &APIError{Status: status, Body: append([]byte(nil), raw...)}
	var envelope struct {
		ErrorCode    string          `json:"error_code"`
		ErrorMessage string          `json:"error_message"`
		Details      json.RawMessage `json:"details"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		api.ErrorCode = envelope.ErrorCode
		api.ErrorMessage = envelope.ErrorMessage
		api.Details = envelope.Details
		if len(envelope.Details) > 0 && string(envelope.Details) != "null" {
			switch envelope.ErrorCode {
			case CodeInsufficientGasBalance:
				var q DeploymentQuote
				if json.Unmarshal(envelope.Details, &q) == nil && q.AccountAddress != "" {
					api.Quote = &q
				}
			default:
				var d AccountFundedDeployment
				if json.Unmarshal(envelope.Details, &d) == nil && d.UserOpHash != "" {
					api.Deployment = &d
				}
			}
		}
	}
	if api.ErrorCode == "" && api.ErrorMessage == "" {
		api.ErrorMessage = strings.TrimSpace(string(raw))
		if api.ErrorMessage == "" {
			api.ErrorMessage = http.StatusText(status)
		}
		if status >= 500 {
			api.ErrorCode = CodeInternalError
		}
	}
	return api
}
