package wallet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultHTTPTimeout = 30 * time.Second
	maxResponseBytes   = 1 << 20 // 1 MiB
	headerAPIKey       = "X-API-Key"
	headerIdempotency  = "Idempotency-Key"
)

// HTTPDoer is satisfied by *http.Client.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// Client talks to Wallet Service with a project API key.
type Client struct {
	baseURL string
	apiKey  string
	http    HTTPDoer
	timeout time.Duration
}

// New validates Config and returns a Client.
func New(cfg Config) (*Client, error) {
	base, err := normalizeBaseURL(cfg.BaseURL, cfg.AllowHTTPLocalhost)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(cfg.APIKey)
	if key == "" {
		return nil, ErrMissingAPIKey
	}
	timeout := cfg.DefaultTimeout
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: timeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return ErrRedirectNotAllowed
			},
		}
	}
	return &Client{
		baseURL: base,
		apiKey:  key,
		http:    httpClient,
		timeout: timeout,
	}, nil
}

// normalizeBaseURL requires an absolute https URL, or http on loopback when
// allowHTTPLocalhost is set.
func normalizeBaseURL(raw string, allowHTTPLocalhost bool) (string, error) {
	base := strings.TrimSpace(raw)
	if base == "" {
		return "", ErrMissingBaseURL
	}
	// Reject query strings before parse normalization: path joins use
	// baseURL+path, so ?env=prod/v1/wallets would keep Path=/gateway.
	if strings.Contains(base, "?") {
		return "", ErrInvalidBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil {
		return "", ErrInvalidBaseURL
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		// ok
	case "http":
		if !allowHTTPLocalhost || !isLoopbackHost(u.Hostname()) {
			return "", ErrInsecureBaseURL
		}
	default:
		return "", ErrInvalidBaseURL
	}
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// CreateWallet creates a counterfactual Kernel wallet (202) or replays (200).
func (c *Client) CreateWallet(ctx context.Context, in CreateWalletInput) (CreateWalletResult, error) {
	if err := requireID(in.IdempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return CreateWalletResult{}, err
	}
	if strings.TrimSpace(in.ExternalAgentID) == "" {
		return CreateWalletResult{}, fmt.Errorf("wallet: external_agent_id is required")
	}
	if in.ChainID == 0 {
		return CreateWalletResult{}, fmt.Errorf("wallet: chain_id is required")
	}
	body := createWalletRequestBody{
		ExternalAgentID: strings.TrimSpace(in.ExternalAgentID),
		ChainID:         in.ChainID,
		IdentityID:      strings.TrimSpace(in.IdentityID),
	}
	var out CreateWalletResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/wallets", in.IdempotencyKey, body, []int{http.StatusOK, http.StatusAccepted}, &out)
	return out, err
}

// GetWallet returns wallet detail including chain snapshot and balance.
func (c *Client) GetWallet(ctx context.Context, walletID string) (WalletDetail, error) {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return WalletDetail{}, err
	}
	path := "/v1/wallets/" + url.PathEscape(walletID)
	var out WalletDetail
	err := c.doJSON(ctx, http.MethodGet, path, "", nil, []int{http.StatusOK}, &out)
	return out, err
}

// GetWalletByExternalID looks up the base Wallet by business id.
func (c *Client) GetWalletByExternalID(ctx context.Context, chainID int64, externalAgentID string) (Wallet, error) {
	if chainID == 0 {
		return Wallet{}, fmt.Errorf("wallet: chain_id is required")
	}
	id := strings.TrimSpace(externalAgentID)
	if id == "" {
		return Wallet{}, fmt.Errorf("wallet: external_agent_id is required")
	}
	path := "/v1/wallets/by-external-id/" + strconv.FormatInt(chainID, 10) + "/" + url.PathEscape(id)
	var out Wallet
	err := c.doJSON(ctx, http.MethodGet, path, "", nil, []int{http.StatusOK}, &out)
	return out, err
}

// GetDeploymentQuote quotes self-funded deployment gas.
func (c *Client) GetDeploymentQuote(ctx context.Context, walletID string) (DeploymentQuote, error) {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return DeploymentQuote{}, err
	}
	path := "/v1/wallets/" + url.PathEscape(walletID) + "/deployment-quote"
	var out DeploymentQuote
	err := c.doJSON(ctx, http.MethodGet, path, "", nil, []int{http.StatusOK}, &out)
	return out, err
}

// DeployWallet submits a self-funded deployment UserOp.
// Idempotency is header-only; body is always {}.
func (c *Client) DeployWallet(ctx context.Context, walletID, idempotencyKey string) (AccountFundedDeployment, error) {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return AccountFundedDeployment{}, err
	}
	if err := requireID(idempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return AccountFundedDeployment{}, err
	}
	path := "/v1/wallets/" + url.PathEscape(walletID) + "/deployments"
	var out AccountFundedDeployment
	err := c.doJSON(ctx, http.MethodPost, path, idempotencyKey, map[string]any{}, []int{http.StatusOK, http.StatusAccepted}, &out)
	return out, err
}

// WaitForDeployment polls GetWallet until DEPLOYED or opts.Timeout / parent cancel.
// When opts.UserOpHash is set, also observes GetUserOperation; submission_unknown
// continues waiting — never opens a new deploy.
//
// Timeout bounds both HTTP calls and the sleep between polls via a derived
// context. Parent cancel/deadline is returned as ctx.Err(); only the wait's own
// deadline becomes ErrWaitTimeout.
func (c *Client) WaitForDeployment(ctx context.Context, walletID string, opts WaitOptions) (Wallet, error) {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return Wallet{}, err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	interval := opts.PollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		if err := waitCtx.Err(); err != nil {
			return Wallet{}, mapWaitError(ctx, err)
		}
		detail, err := c.GetWallet(waitCtx, walletID)
		if err != nil {
			if waitCtx.Err() != nil {
				return Wallet{}, mapWaitError(ctx, waitCtx.Err())
			}
			if !IsRetryable(err) {
				return Wallet{}, err
			}
		} else if detail.DeploymentStatus == DeploymentStatusDeployed {
			return detail.Wallet, nil
		}

		if hash := strings.TrimSpace(opts.UserOpHash); hash != "" {
			op, opErr := c.GetUserOperation(waitCtx, hash)
			if opErr != nil {
				if waitCtx.Err() != nil {
					return Wallet{}, mapWaitError(ctx, waitCtx.Err())
				}
			} else {
				switch op.Status {
				case UserOpStatusSucceeded:
					// Wallet row may lag; keep polling GetWallet briefly.
				case UserOpStatusFailed, UserOpStatusReverted:
					return Wallet{}, &APIError{
						Status:       http.StatusOK,
						ErrorCode:    CodeDeploymentRejected,
						ErrorMessage: fmt.Sprintf("deployment user operation %s ended as %s", hash, op.Status),
					}
				}
			}
		}

		timer := time.NewTimer(interval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return Wallet{}, mapWaitError(ctx, waitCtx.Err())
		case <-timer.C:
		}
	}
}

// mapWaitError prefers the caller's context error over ErrWaitTimeout so Cancel
// and parent deadlines stay distinguishable from the wait Timeout.
func mapWaitError(parent context.Context, waitErr error) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if errors.Is(waitErr, context.DeadlineExceeded) {
		return ErrWaitTimeout
	}
	return waitErr
}

// ListAllowlist lists allowlist entries for a wallet.
func (c *Client) ListAllowlist(ctx context.Context, walletID string) ([]AllowlistEntry, error) {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return nil, err
	}
	path := "/v1/wallets/" + url.PathEscape(walletID) + "/allowlist"
	var out allowlistListResponse
	if err := c.doJSON(ctx, http.MethodGet, path, "", nil, []int{http.StatusOK}, &out); err != nil {
		return nil, err
	}
	if out.Entries == nil {
		return []AllowlistEntry{}, nil
	}
	return out.Entries, nil
}

// AddAllowlist upserts an allowlist entry. IdempotencyKey is required.
func (c *Client) AddAllowlist(ctx context.Context, walletID string, in AllowlistInput) (AllowlistEntry, error) {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return AllowlistEntry{}, err
	}
	if err := requireID(in.IdempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return AllowlistEntry{}, err
	}
	if strings.TrimSpace(in.Address) == "" || strings.TrimSpace(in.CreatedBy) == "" {
		return AllowlistEntry{}, fmt.Errorf("wallet: address and created_by are required")
	}
	body := allowlistRequestBody{
		ChainID:        in.ChainID,
		Address:        strings.TrimSpace(in.Address),
		AllowedActions: strings.TrimSpace(in.AllowedActions),
		CreatedBy:      strings.TrimSpace(in.CreatedBy),
		Label:          strings.TrimSpace(in.Label),
	}
	path := "/v1/wallets/" + url.PathEscape(walletID) + "/allowlist"
	var out AllowlistEntry
	err := c.doJSON(ctx, http.MethodPost, path, in.IdempotencyKey, body, []int{http.StatusOK}, &out)
	return out, err
}

// RemoveAllowlist revokes an allowlist entry (idempotent 200 when already revoked).
func (c *Client) RemoveAllowlist(ctx context.Context, walletID, entryID string) error {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return err
	}
	if strings.TrimSpace(entryID) == "" {
		return fmt.Errorf("wallet: entry id is required")
	}
	path := "/v1/wallets/" + url.PathEscape(walletID) + "/allowlist/" + url.PathEscape(entryID)
	var out AllowlistEntry
	return c.doJSON(ctx, http.MethodDelete, path, "", nil, []int{http.StatusOK}, &out)
}

// Transfer submits a restricted transfer UserOp. IdempotencyKey is required.
func (c *Client) Transfer(ctx context.Context, walletID string, in TransferInput) (UserOp, error) {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return UserOp{}, err
	}
	if err := requireID(in.IdempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return UserOp{}, err
	}
	if strings.TrimSpace(in.Receiver) == "" || strings.TrimSpace(in.TokenAddress) == "" || strings.TrimSpace(in.Amount) == "" {
		return UserOp{}, fmt.Errorf("wallet: receiver, token_address, and amount are required")
	}
	src := strings.TrimSpace(in.RequestSource)
	if src == "" {
		src = RequestSourceAPI
	}
	body := transferRequestBody{
		Receiver:      strings.TrimSpace(in.Receiver),
		TokenAddress:  strings.TrimSpace(in.TokenAddress),
		Amount:        strings.TrimSpace(in.Amount),
		RequestSource: src,
	}
	path := "/v1/wallets/" + url.PathEscape(walletID) + "/transfers"
	var out UserOp
	err := c.doJSON(ctx, http.MethodPost, path, in.IdempotencyKey, body, []int{http.StatusAccepted}, &out)
	return out, err
}

// GetUserOperation fetches a UserOperation by hash (not a plain tx hash).
func (c *Client) GetUserOperation(ctx context.Context, userOpHash string) (UserOp, error) {
	hash := strings.TrimSpace(userOpHash)
	if hash == "" {
		return UserOp{}, fmt.Errorf("wallet: user_op_hash is required")
	}
	path := "/v1/user-operations/" + url.PathEscape(hash)
	var out UserOp
	err := c.doJSON(ctx, http.MethodGet, path, "", nil, []int{http.StatusOK}, &out)
	return out, err
}

// GetAuthMode returns the wallet protection mode (LEGACY / AGENT_AUTH_REQUIRED).
func (c *Client) GetAuthMode(ctx context.Context, walletID string) (AuthModeView, error) {
	if err := requireID(walletID, ErrMissingWalletID); err != nil {
		return AuthModeView{}, err
	}
	path := "/v1/wallets/" + url.PathEscape(walletID) + "/auth-mode"
	var out AuthModeView
	err := c.doJSON(ctx, http.MethodGet, path, "", nil, []int{http.StatusOK}, &out)
	return out, err
}

// SetAuthMode updates the wallet protection mode. Always expects HTTP 200.
// IdempotencyKey is required; SDK never invents one.
// Setting LEGACY requires Confirmation=DISABLE_AGENT_AUTH (server-enforced).
// This is pre-binding wallet admin state — not Auth SwitchToAuthPaymentMode.
func (c *Client) SetAuthMode(ctx context.Context, in SetAuthModeInput) (AuthModeView, error) {
	if err := requireID(in.WalletID, ErrMissingWalletID); err != nil {
		return AuthModeView{}, err
	}
	if err := requireID(in.IdempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return AuthModeView{}, err
	}
	mode := strings.TrimSpace(in.AuthMode)
	if mode == "" {
		return AuthModeView{}, fmt.Errorf("wallet: auth_mode is required")
	}
	body := setAuthModeRequestBody{
		AuthMode:     mode,
		Reason:       strings.TrimSpace(in.Reason),
		Confirmation: strings.TrimSpace(in.Confirmation),
	}
	path := "/v1/wallets/" + url.PathEscape(in.WalletID) + "/auth-mode"
	var out AuthModeView
	err := c.doJSON(ctx, http.MethodPut, path, in.IdempotencyKey, body, []int{http.StatusOK}, &out)
	return out, err
}

// CreateResourceControlAssertion issues a resource-control assertion for Auth
// CreateBinding. Path is global /v1/auth-resource-control-assertions (not under
// /wallets/{id}). Expects 201 on first success and 200 on idempotent replay.
// Uses project X-API-Key only — never Controller Key or Runtime signing headers.
func (c *Client) CreateResourceControlAssertion(ctx context.Context, in CreateResourceControlAssertionInput) (ResourceControlAssertionResult, error) {
	if err := requireID(in.IdempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return ResourceControlAssertionResult{}, err
	}
	if strings.TrimSpace(in.ChallengeToken) == "" {
		return ResourceControlAssertionResult{}, fmt.Errorf("wallet: challenge_token is required")
	}
	body := createResourceControlAssertionRequestBody{
		ChallengeToken: strings.TrimSpace(in.ChallengeToken),
		Resource:       in.Resource,
		Grant:          in.Grant,
		GrantLimits:    in.GrantLimits,
	}
	var out ResourceControlAssertionResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth-resource-control-assertions", in.IdempotencyKey, body, []int{http.StatusOK, http.StatusCreated}, &out)
	return out, err
}

// CreateWalletExitAssertion issues a purpose-limited exit authorization for Auth
// pre-bind DisablePaymentProtection (WALLET_DIRECT). Path is global
// /v1/auth-wallet-exit-assertions. Expects 201 on first success and 200 on replay.
// Uses project X-API-Key only — never Controller Key.
func (c *Client) CreateWalletExitAssertion(ctx context.Context, in CreateWalletExitAssertionInput) (WalletExitAssertionResult, error) {
	if err := requireID(in.IdempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return WalletExitAssertionResult{}, err
	}
	walletID := strings.TrimSpace(in.WalletID)
	authProjectID := strings.TrimSpace(in.AuthProjectID)
	if walletID == "" {
		return WalletExitAssertionResult{}, fmt.Errorf("wallet: wallet_id is required")
	}
	if authProjectID == "" {
		return WalletExitAssertionResult{}, fmt.Errorf("wallet: auth_project_id is required")
	}
	body := createWalletExitAssertionRequestBody{
		WalletID:      walletID,
		AuthProjectID: authProjectID,
	}
	var out WalletExitAssertionResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth-wallet-exit-assertions", in.IdempotencyKey, body, []int{http.StatusOK, http.StatusCreated}, &out)
	return out, err
}

// EnsurePaymentReadiness checks DEPLOYED + payment allowlist + Permit2 allowance
// (and may submit Approve). Prefer calling this before SetAuthMode(AGENT_AUTH_REQUIRED).
// READY → 200; SETUP_IN_PROGRESS → 202 (both are success responses here).
// IdempotencyKey must be CanonicalPaymentReadyKey(...); SDK never invents one.
func (c *Client) EnsurePaymentReadiness(ctx context.Context, in PaymentReadinessInput) (PaymentReadinessResult, error) {
	if err := requireID(in.WalletID, ErrMissingWalletID); err != nil {
		return PaymentReadinessResult{}, err
	}
	if err := requireID(in.IdempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return PaymentReadinessResult{}, err
	}
	if in.ChainID == 0 {
		return PaymentReadinessResult{}, fmt.Errorf("wallet: chain_id is required")
	}
	asset := strings.TrimSpace(in.Asset)
	receiver := strings.TrimSpace(in.Receiver)
	if asset == "" || receiver == "" {
		return PaymentReadinessResult{}, fmt.Errorf("wallet: asset and receiver are required")
	}
	body := paymentReadinessRequestBody{
		ChainID:  in.ChainID,
		Asset:    asset,
		Receiver: receiver,
	}
	path := "/v1/wallets/" + url.PathEscape(in.WalletID) + "/payment-readiness"
	var out PaymentReadinessResult
	err := c.doJSON(ctx, http.MethodPost, path, in.IdempotencyKey, body, []int{http.StatusOK, http.StatusAccepted}, &out)
	return out, err
}

// CreatePermit2Approval submits a Permit2 Approve UserOp for the configured
// USDT allowance. Prefer EnsurePaymentReadiness when you only need readiness;
// use this when you need the UserOp explicitly.
// First success → 202; idempotent replay → 200.
// IdempotencyKey must be CanonicalPermit2SetupKey(...). Do this before
// SetAuthMode(AGENT_AUTH_REQUIRED) when performing explicit setup.
func (c *Client) CreatePermit2Approval(ctx context.Context, in CreatePermit2ApprovalInput) (CreatePermit2ApprovalResult, error) {
	if err := requireID(in.WalletID, ErrMissingWalletID); err != nil {
		return CreatePermit2ApprovalResult{}, err
	}
	if err := requireID(in.IdempotencyKey, ErrMissingIdempotencyKey); err != nil {
		return CreatePermit2ApprovalResult{}, err
	}
	if in.ChainID == 0 {
		return CreatePermit2ApprovalResult{}, fmt.Errorf("wallet: chain_id is required")
	}
	payer := strings.TrimSpace(in.PayerProjectID)
	asset := strings.TrimSpace(in.Asset)
	approvalID := strings.TrimSpace(in.ApprovalID)
	if payer == "" || asset == "" || approvalID == "" {
		return CreatePermit2ApprovalResult{}, fmt.Errorf("wallet: payer_project_id, asset, and approval_id are required")
	}
	policy := strings.TrimSpace(in.ApprovalPolicy)
	if policy == "" {
		policy = Permit2ApprovalPolicy
	}
	body := permit2ApprovalRequestBody{
		PayerProjectID: payer,
		ChainID:        in.ChainID,
		Asset:          asset,
		ApprovalPolicy: policy,
		ApprovalID:     approvalID,
	}
	path := "/v1/wallets/" + url.PathEscape(in.WalletID) + "/payment-setup/permit2-approval"
	var out CreatePermit2ApprovalResult
	err := c.doJSON(ctx, http.MethodPost, path, in.IdempotencyKey, body, []int{http.StatusOK, http.StatusAccepted}, &out)
	return out, err
}

func (c *Client) doJSON(ctx context.Context, method, path, idempotencyKey string, body any, okStatuses []int, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("wallet: encode request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("wallet: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set(headerAPIKey, c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key := strings.TrimSpace(idempotencyKey); key != "" {
		req.Header.Set(headerIdempotency, key)
	}

	res, err := c.http.Do(req)
	if err != nil {
		return wrapTransportErr(ctx, err)
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
	if err != nil {
		return wrapTransportErr(ctx, fmt.Errorf("read response: %w", err))
	}

	for _, code := range okStatuses {
		if res.StatusCode == code {
			if out == nil || len(raw) == 0 {
				return nil
			}
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("wallet: decode response: %w", err)
			}
			return nil
		}
	}
	return decodeAPIError(res.StatusCode, raw)
}

func requireID(v string, sentinel error) error {
	if strings.TrimSpace(v) == "" {
		return sentinel
	}
	return nil
}

// wrapTransportErr maps HTTP client / body-read timeouts to ErrRequestTimeout
// when the caller's context was not canceled. Caller deadline is preserved so
// WaitForDeployment can distinguish ErrWaitTimeout via waitCtx.Err().
func wrapTransportErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() == context.Canceled || errors.Is(err, context.Canceled) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if ctx.Err() == context.DeadlineExceeded {
		// Let WaitForDeployment map via waitCtx / parent ctx.
		return fmt.Errorf("wallet: transport: %w", err)
	}
	if errors.Is(err, context.DeadlineExceeded) || isNetTimeout(err) {
		return fmt.Errorf("%w", ErrRequestTimeout)
	}
	return fmt.Errorf("wallet: transport: %w", err)
}

func isNetTimeout(err error) bool {
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return false
}
