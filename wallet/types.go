package wallet

import (
	"encoding/json"
	"time"
)

// Status / policy enums mirror wallet-external.v1.yaml.

const (
	DeploymentStatusPredicted = "PREDICTED"
	DeploymentStatusDeploying = "DEPLOYING"
	DeploymentStatusDeployed  = "DEPLOYED"

	DeploymentGasPolicyAccountFunded     = "ACCOUNT_FUNDED"
	DeploymentGasPolicyPlatformSponsored = "PLATFORM_SPONSORED"

	WalletStatusActive  = "ACTIVE"
	WalletStatusPaused  = "PAUSED"
	WalletStatusRevoked = "REVOKED"

	UserOpStatusBuilt     = "BUILT"
	UserOpStatusSigned    = "SIGNED"
	UserOpStatusSubmitted = "SUBMITTED"
	UserOpStatusIncluded  = "INCLUDED"
	UserOpStatusSucceeded = "SUCCEEDED"
	UserOpStatusReverted  = "REVERTED"
	UserOpStatusFailed    = "FAILED"

	UserOpTypeDeploy   = "DEPLOY"
	UserOpTypeTransfer = "TRANSFER"

	AllowlistStatusActive  = "ACTIVE"
	AllowlistStatusRevoked = "REVOKED"

	TokenBOTNative = "BOT_NATIVE"

	RequestSourceAPI     = "API"
	RequestSourceConsole = "CONSOLE"
	RequestSourceAdmin   = "ADMIN"

	// AuthMode* are wallet protection modes (GET/PUT .../auth-mode).
	// SetAuthMode(AGENT_AUTH_REQUIRED) is pre-binding wallet admin state —
	// not Auth SwitchToAuthPaymentMode (that lives in agentauth-go).
	AuthModeLegacy            = "LEGACY"
	AuthModeAgentAuthRequired = "AGENT_AUTH_REQUIRED"
	AuthModeSourceMigration   = "MIGRATION"
	AuthModeSourceManual      = "MANUAL"
	// AuthModeDowngradeConfirm must be sent as confirmation when setting LEGACY.
	AuthModeDowngradeConfirm = "DISABLE_AGENT_AUTH"

	// Payment readiness / Permit2 setup (P1 Auth pre-binding).
	PaymentReadinessStatusReady           = "READY"
	PaymentReadinessStatusSetupInProgress = "SETUP_IN_PROGRESS"
	// Permit2ApprovalPolicy is the only policy Wallet Service accepts.
	Permit2ApprovalPolicy = "K0_CONFIGURED_LIMIT"

	ChainIDBohrTestnet int64 = 968
	ChainIDBOTMainnet  int64 = 677
)

// Config configures the Wallet HTTP client.
type Config struct {
	BaseURL string
	APIKey  string
	// HTTPClient overrides the default transport. When nil, New installs an
	// *http.Client that refuses redirects (CheckRedirect). A custom HTTPDoer
	// must enforce the same redirect policy; the SDK cannot stop a custom
	// Doer from forwarding X-API-Key to a redirect hop.
	HTTPClient     HTTPDoer
	DefaultTimeout time.Duration
	// AllowHTTPLocalhost permits http:// only for localhost / loopback hosts.
	// Production BaseURL must be absolute https://.
	AllowHTTPLocalhost bool
}

// CreateWalletInput is the body for POST /v1/wallets.
// IdempotencyKey is required (header); SDK never invents one.
// External projects must not send callback_url; the field is not exposed.
type CreateWalletInput struct {
	ExternalAgentID string
	ChainID         int64
	IdentityID      string
	IdempotencyKey  string
}

// CreateWalletResult is the create / idempotent-replay response.
type CreateWalletResult struct {
	Wallet     Wallet      `json:"wallet"`
	Replayed   bool        `json:"replayed"`
	NextAction *NextAction `json:"next_action,omitempty"`
}

// NextAction points at the next suggested API call after create.
type NextAction struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// Wallet is the base wallet object returned by list-by-external-id and embedded in detail.
type Wallet struct {
	WalletID            string    `json:"wallet_id"`
	ProjectID           string    `json:"project_id"`
	ExternalAgentID     string    `json:"external_agent_id"`
	IdentityID          *string   `json:"identity_id"`
	ChainID             int64     `json:"chain_id"`
	OwnerAddress        string    `json:"owner_address"`
	AccountAddress      string    `json:"account_address"`
	DeploymentStatus    string    `json:"deployment_status"`
	DeploymentGasPolicy string    `json:"deployment_gas_policy,omitempty"`
	Status              string    `json:"status"`
	DeployTxHash        *string   `json:"deploy_tx_hash"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// WalletDetail is GET /v1/wallets/{id} (wallet + chain snapshot + balance).
type WalletDetail struct {
	Wallet
	GasFundingTxHash *string        `json:"gas_funding_tx_hash"`
	DeployedAt       *time.Time     `json:"deployed_at"`
	Chain            ChainSnapshot  `json:"chain"`
	LatestUserOp     *UserOp        `json:"latest_user_op"`
	Balance          BalanceSummary `json:"balance"`
}

// ChainSnapshot is the creation-time Kernel / EntryPoint snapshot.
type ChainSnapshot struct {
	ChainID          int64  `json:"chain_id"`
	AccountImpl      string `json:"account_impl"`
	AccountFactory   string `json:"account_factory"`
	EntryPoint       string `json:"entry_point"`
	KernelVersion    string `json:"kernel_version"`
	ValidatorAddress string `json:"validator_address"`
	Salt             string `json:"salt"`
}

// BalanceSummary is a best-effort balance view; Unavailable explains RPC misses.
type BalanceSummary struct {
	Native          *string            `json:"native"`
	NativeSpendable *string            `json:"native_spendable"`
	GasReserve      *string            `json:"gas_reserve"`
	Tokens          []TokenBalanceView `json:"tokens,omitempty"`
	FetchedAt       *time.Time         `json:"fetched_at"`
	Unavailable     string             `json:"unavailable,omitempty"`
}

// TokenBalanceView is one ERC-20 (or similar) balance row.
type TokenBalanceView struct {
	TokenAddress string `json:"token_address"`
	Symbol       string `json:"symbol,omitempty"`
	Decimals     *int   `json:"decimals"`
	Balance      string `json:"balance,omitempty"`
	Spendable    string `json:"spendable,omitempty"`
	Unavailable  string `json:"unavailable,omitempty"`
}

// DeploymentQuote is GET .../deployment-quote (and 422 INSUFFICIENT_GAS_BALANCE details).
type DeploymentQuote struct {
	ChainID            int64     `json:"chain_id"`
	AccountAddress     string    `json:"account_address"`
	CurrentBalance     string    `json:"current_balance"`
	RequiredBalance    string    `json:"required_balance"`
	RecommendedDeposit string    `json:"recommended_deposit"`
	FundingRequired    bool      `json:"funding_required"`
	ExpiresAt          time.Time `json:"expires_at"`
}

// AccountFundedDeployment is the self-funded deploy response (not a full UserOp).
type AccountFundedDeployment struct {
	WalletID          string  `json:"wallet_id"`
	ChainID           int64   `json:"chain_id"`
	UserOpHash        string  `json:"user_op_hash"`
	Status            string  `json:"status"`
	DeploymentStatus  string  `json:"deployment_status"`
	SubmissionUnknown bool    `json:"submission_unknown,omitempty"`
	TxHash            *string `json:"tx_hash,omitempty"`
	GasCost           *string `json:"gas_cost,omitempty"`
}

// AllowlistInput is POST .../allowlist.
type AllowlistInput struct {
	ChainID        int64
	Address        string
	AllowedActions string
	CreatedBy      string
	Label          string
	IdempotencyKey string
}

// AllowlistEntry is one allowlist row.
type AllowlistEntry struct {
	EntryID        string    `json:"entry_id"`
	WalletID       string    `json:"wallet_id"`
	ChainID        int64     `json:"chain_id"`
	Address        string    `json:"address"`
	Label          *string   `json:"label"`
	AllowedActions string    `json:"allowed_actions"`
	Status         string    `json:"status"`
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TransferInput is POST .../transfers.
type TransferInput struct {
	Receiver       string
	TokenAddress   string
	Amount         string
	RequestSource  string
	IdempotencyKey string
}

// UserOp is GET /v1/user-operations/{hash} (and transfer 202 body).
type UserOp struct {
	UserOpHash        string    `json:"user_op_hash"`
	WalletID          string    `json:"wallet_id"`
	ChainID           int64     `json:"chain_id"`
	OpType            string    `json:"op_type"`
	Status            string    `json:"status"`
	Sender            string    `json:"sender"`
	Nonce             *string   `json:"nonce"`
	Receiver          *string   `json:"receiver"`
	TokenAddress      *string   `json:"token_address"`
	Amount            *string   `json:"amount"`
	BundlerRef        *string   `json:"bundler_ref"`
	TxHash            *string   `json:"tx_hash"`
	BlockNumber       *int64    `json:"block_number"`
	GasCost           *string   `json:"gas_cost"`
	Attempt           int       `json:"attempt"`
	LastError         *string   `json:"last_error"`
	SubmissionUnknown bool      `json:"submission_unknown,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// WaitOptions controls WaitForDeployment polling.
type WaitOptions struct {
	UserOpHash   string
	Timeout      time.Duration
	PollInterval time.Duration
}

// SetAuthModeInput is PUT /v1/wallets/{walletId}/auth-mode.
// IdempotencyKey is required (header); SDK never invents one.
// Confirmation must be DISABLE_AGENT_AUTH when AuthMode is LEGACY.
type SetAuthModeInput struct {
	WalletID       string
	AuthMode       string // LEGACY | AGENT_AUTH_REQUIRED
	Reason         string
	Confirmation   string
	IdempotencyKey string
}

// AuthModeView is GET/PUT .../auth-mode response.
// UpdatedAt may be null for migration defaults (AuthModeSourceMigration).
type AuthModeView struct {
	WalletID       string     `json:"wallet_id"`
	AuthMode       string     `json:"auth_mode"`
	AuthModeSource string     `json:"auth_mode_source"`
	UpdatedAt      *time.Time `json:"updated_at"`
	Replayed       bool       `json:"replayed"`
}

// CreateResourceControlAssertionInput is POST /v1/auth-resource-control-assertions.
// Resource / Grant / GrantLimits must match the Auth binding challenge; do not
// invent payer. Pass opaque JSON matching the live Wallet Service shapes.
type CreateResourceControlAssertionInput struct {
	ChallengeToken string
	Resource       json.RawMessage
	Grant          json.RawMessage
	GrantLimits    json.RawMessage
	IdempotencyKey string
}

// ResourceControlAssertionResult is the assertion API response.
// ResourceControlAssertion is handed to Auth CreateBinding as-is.
type ResourceControlAssertionResult struct {
	ResourceControlAssertion string          `json:"resource_control_assertion"`
	Resource                 json.RawMessage `json:"resource"`
	Grant                    json.RawMessage `json:"grant"`
	GrantLimits              json.RawMessage `json:"grant_limits"`
	ExpiresAt                time.Time       `json:"expires_at"`
	Replayed                 bool            `json:"replayed"`
}

// CreateWalletExitAssertionInput is POST /v1/auth-wallet-exit-assertions.
// AuthProjectID is the Auth Controller project that will call DisablePaymentProtection.
// Uses project X-API-Key only — never Controller Key.
type CreateWalletExitAssertionInput struct {
	WalletID       string
	AuthProjectID  string
	IdempotencyKey string
}

// WalletExitAssertionResult is handed to Auth DisablePaymentProtection as
// WalletExitAssertion for pre-bind (zero history) WALLET_DIRECT exit.
type WalletExitAssertionResult struct {
	WalletExitAssertion string    `json:"wallet_exit_assertion"`
	WalletID            string    `json:"wallet_id"`
	WalletProjectID     string    `json:"wallet_project_id"`
	AuthProjectID       string    `json:"auth_project_id"`
	Purpose             string    `json:"purpose"`
	ExpiresAt           time.Time `json:"expires_at"`
	Replayed            bool      `json:"replayed"`
}

// PaymentReadinessInput is POST /v1/wallets/{walletId}/payment-readiness.
// IdempotencyKey must be CanonicalPaymentReadyKey(walletID, chainID, asset);
// the SDK never invents one.
type PaymentReadinessInput struct {
	WalletID       string
	ChainID        int64
	Asset          string // configured USDT address
	Receiver       string // non-zero; used for PAYMENT/ALL allowlist check
	IdempotencyKey string
}

// PaymentReadinessResult is the readiness answer.
// READY → HTTP 200; SETUP_IN_PROGRESS → HTTP 202 (Approve outstanding).
type PaymentReadinessResult struct {
	Status     string `json:"status"`
	UserOpHash string `json:"user_op_hash,omitempty"`
	Replayed   bool   `json:"replayed,omitempty"`
}

// CreatePermit2ApprovalInput is POST .../payment-setup/permit2-approval.
// Body must not include target/spender/amount/calldata (server rejects unknowns).
// IdempotencyKey must be CanonicalPermit2SetupKey(walletID, chainID, asset).
// Call before SetAuthMode(AGENT_AUTH_REQUIRED) when doing explicit setup.
type CreatePermit2ApprovalInput struct {
	WalletID       string
	PayerProjectID string // must equal the API Key's project
	ChainID        int64
	Asset          string
	ApprovalPolicy string // default Permit2ApprovalPolicy when empty
	ApprovalID     string
	IdempotencyKey string
}

// CreatePermit2ApprovalResult unwraps the permit2-approval response envelope.
type CreatePermit2ApprovalResult struct {
	UserOperation UserOp `json:"user_operation"`
	Replayed      bool   `json:"replayed"`
}

type allowlistListResponse struct {
	Entries []AllowlistEntry `json:"entries"`
}

type createWalletRequestBody struct {
	ExternalAgentID string `json:"external_agent_id"`
	ChainID         int64  `json:"chain_id"`
	IdentityID      string `json:"identity_id,omitempty"`
	IdempotencyKey  string `json:"idempotency_key,omitempty"`
}

type allowlistRequestBody struct {
	ChainID        int64  `json:"chain_id,omitempty"`
	Address        string `json:"address"`
	AllowedActions string `json:"allowed_actions,omitempty"`
	CreatedBy      string `json:"created_by"`
	Label          string `json:"label,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type transferRequestBody struct {
	Receiver       string `json:"receiver"`
	TokenAddress   string `json:"token_address"`
	Amount         string `json:"amount"`
	RequestSource  string `json:"request_source"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type setAuthModeRequestBody struct {
	AuthMode     string `json:"auth_mode"`
	Reason       string `json:"reason"`
	Confirmation string `json:"confirmation,omitempty"`
}

type createResourceControlAssertionRequestBody struct {
	ChallengeToken string          `json:"challenge_token"`
	Resource       json.RawMessage `json:"resource"`
	Grant          json.RawMessage `json:"grant"`
	GrantLimits    json.RawMessage `json:"grant_limits"`
}

type createWalletExitAssertionRequestBody struct {
	WalletID      string `json:"wallet_id"`
	AuthProjectID string `json:"auth_project_id"`
}

type paymentReadinessRequestBody struct {
	ChainID  int64  `json:"chain_id"`
	Asset    string `json:"asset"`
	Receiver string `json:"receiver"`
}

type permit2ApprovalRequestBody struct {
	PayerProjectID string `json:"payer_project_id"`
	ChainID        int64  `json:"chain_id"`
	Asset          string `json:"asset"`
	ApprovalPolicy string `json:"approval_policy"`
	ApprovalID     string `json:"approval_id"`
}
