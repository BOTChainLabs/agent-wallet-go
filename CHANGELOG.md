# Changelog

## 0.1.0

- Initial server-side Wallet SDK aligned with OpenAPI `wallet-external.v1` `0.1.0`.
- `wallet` package: create / get / quote / self-funded deploy / wait / allowlist / transfer / get UserOp.
- Error helpers: `IsRetryable`, `IsInsufficientGasBalance`, `IsSubmissionUnknown`.
- `ErrRequestTimeout` / transport deadlines are `IsRetryable` (retry write ops with the same idempotency key); `context.Canceled` is not.
- `WaitForDeployment` Timeout bounds HTTP polls and sleep via a derived context (`ErrWaitTimeout` vs parent cancel).
- Example: `examples/self_funded_deploy` for chain 968 with stable default external id / idempotency keys for resume.
- Example resumes in-flight deploy on `DEPLOYMENT_IN_PROGRESS` via same deploy idempotency key; helper `IsDeploymentInProgress`.
- Example treats `WALLET_ALREADY_DEPLOYED` on quote as create-snapshot lag (re-get wallet); helpers `IsWalletAlreadyDeployed`; quote retries are looped with ctx-aware sleep.

## Unreleased
