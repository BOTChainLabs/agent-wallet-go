# agent-wallet-go

BOT Chain **server-side wallet SDK** (Go). Your backend holds a project API Key and calls Wallet Service for counterfactual wallet creation, deployment quotes, self-funded deploy, allowlist, and constrained transfers.

Owner private keys are held by the platform Key Worker. This SDK **does not accept or store** Owner keys, and does not build UserOperations or fill Gas itself. Signing and on-chain submission are done by Wallet API.

| Chain | chain ID | Notes |
| --- | --- | --- |
| Bohr testnet | `968` | Required for current examples and acceptance |
| BOT mainnet | `677` | Requires platform project and chain configuration |

Aligned with [`agent-wallet-ts`](../agent-wallet-ts/) on method surface and error semantics. **Not** the same product as [`agentpay-kernel-payer-go`](../agentpay-kernel-payer-go/) (payment SDK) or [`agent-identity-go`](../agent-identity-go/) (on-chain identity).

## Install

```bash
go get github.com/BOTChainLabs/agent-wallet-go@v0.1.1
```

```go
import "github.com/BOTChainLabs/agent-wallet-go/wallet"
```

For local integration with `wallet-service`, you may `replace` to this directory. Published consumers must depend on a git tag.

## Quick start

```go
client, err := wallet.New(wallet.Config{
    BaseURL: "https://wallet-api.bohr.life",
    APIKey:  os.Getenv("WALLET_API_KEY"),
})
if err != nil {
    return err
}

created, err := client.CreateWallet(ctx, wallet.CreateWalletInput{
    ExternalAgentID: "agent_demo_001",
    ChainID:         968,
    IdempotencyKey:  wallet.GenerateIdempotencyKey(), // required on write ops; caller must supply
})
```

Write operations that create side effects with ambiguous retry semantics (create / self-funded deploy / **add** allowlist / transfer) **must** include an idempotency key. If omitted, the SDK errors locally and **does not** generate one silently. `RemoveAllowlist` is exempt: it has no idempotency-key parameter; repeating DELETE on an already-`REVOKED` entry still returns 200 (natural idempotency by `entry_id` + target status).

### Self-funded deploy

```go
quote, err := client.GetDeploymentQuote(ctx, walletID)
// When funding_required, send ≥ recommended_deposit (decimal string in smallest unit)
// to quote.AccountAddress

dep, err := client.DeployWallet(ctx, walletID, deployIdempotencyKey) // header only; body {}
if wallet.IsInsufficientGasBalance(err) {
    // Read (*wallet.APIError).Quote → fund → retry with the same deployIdempotencyKey
}
w, err := client.WaitForDeployment(ctx, walletID, wallet.WaitOptions{
    UserOpHash: dep.UserOpHash,
})
```

On `submission_unknown` / `DEPLOYMENT_SUBMISSION_UNAVAILABLE`: keep calling `WaitForDeployment` or replay with the **same** key — **do not** start a new deploy. On `DEPLOYMENT_REJECTED`: use a **new** idempotency key.

### Error helpers

| Helper | Meaning |
| --- | --- |
| `wallet.IsRetryable(err)` | 503 / 5xx, `ErrRequestTimeout` (HTTP timeout), `ErrWaitTimeout`; back off then retry with the **same** idempotency key or look up the result. `context.Canceled` is not retryable |
| `wallet.IsInsufficientGasBalance(err)` | 422; details is a full quote |
| `wallet.IsDeploymentInProgress(err)` | 409; active deploy; replay with the original deploy key, then wait |
| `wallet.IsWalletAlreadyDeployed(err)` | 409; already deployed; re-`GetWallet` and continue |
| `wallet.IsSubmissionUnknown(err)` | Whether submission landed on-chain is unconfirmed |

Distinguish `user_op_hash` (ERC-4337) from `tx_hash` (on-chain transaction).

## Example

```bash
cp .env.example .env   # set WALLET_API_KEY
set -a && source .env && set +a
go run ./examples/self_funded_deploy
# Optional: TRANSFER_TO=0x... to continue allowlist + transfer
```

The example uses stable `EXTERNAL_AGENT_ID` and per-step idempotency keys (see `.env.example`). After funding, a restart replays the same wallet / deploy / transfer instead of creating a second run. If deploy was submitted but not yet `DEPLOYED`, the quote may return `DEPLOYMENT_IN_PROGRESS`: the example replays `DeployWallet` with the same `DEPLOY_IDEMPOTENCY_KEY`, then waits. For a fresh run, change `EXTERNAL_AGENT_ID` (and related keys); after `DEPLOYMENT_REJECTED`, change `DEPLOY_IDEMPOTENCY_KEY`. It only prints the funding address and amount and polls the quote — **no on-chain transfer private key is bundled**.

## API surface

| Method | HTTP |
| --- | --- |
| `CreateWallet` | `POST /v1/wallets` |
| `GetWallet` | `GET /v1/wallets/{id}` → `WalletDetail` |
| `GetWalletByExternalID` | `GET /v1/wallets/by-external-id/...` |
| `GetDeploymentQuote` | `GET .../deployment-quote` |
| `DeployWallet` | `POST .../deployments` |
| `WaitForDeployment` | Polls `GetWallet` (optionally also UserOp) |
| `ListAllowlist` / `AddAllowlist` / `RemoveAllowlist` | allowlist |
| `Transfer` / `GetUserOperation` | transfer and Op lookup |

Out of scope: platform-sponsored `provision` / `POST .../deploy`, and the six AgentPay payment endpoints. Contract: `wallet-service/docs/openapi/wallet-external.v1.yaml` (`0.1.0`).

## Security

- Keep `WALLET_API_KEY` in backend env / a secret store — never in browsers or mobile apps.
- `BaseURL` must be absolute `https://`. Local `http://` is only allowed with `AllowHTTPLocalhost` on loopback hosts (`localhost` / `127.0.0.0/8` / `::1`).
- The default HTTP client refuses redirects so `X-API-Key` is not forwarded to a next hop. Injected `HTTPClient` implementations must enforce the same policy.
- `CreateWalletInput` does not expose `callback_url`; external projects must omit that field server-side as well.
- The example uses `.env` (gitignored); `.env.example` has variable names only.
- API Keys are not written to logs by default.

## Testing

```bash
GOPROXY=off GOMODCACHE="$HOME/go/pkg/mod" go test ./... -count=1
```
