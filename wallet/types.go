package wallet

import "time"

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
	HTTPClient HTTPDoer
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
