# agent-wallet-go

BOT Chain **服务端钱包 SDK**（Go）。项目后端持项目 API Key，调用 Wallet Service 完成反事实建户、部署报价、自付部署、白名单与受限转账。

Owner 私钥由平台 Key Worker 保管；本 SDK **不接收、不存储** Owner 私钥，也不构造 UserOperation / 自填 Gas。签名与上链由 Wallet API 完成。

| 链 | chain ID | 说明 |
| --- | --- | --- |
| Bohr 测试网 | `968` | 本期示例与验收必验 |
| BOT 主网 | `677` | 需平台开通项目与链配置 |

与 [`agent-wallet-ts`](../agent-wallet-ts/) 方法面、错误语义对齐；与 [`agentpay-kernel-payer-go`](../agentpay-kernel-payer-go/)（付款 SDK）、[`agent-identity-go`](../agent-identity-go/)（链直连身份）**不是同一个产品**。

## 安装

```bash
go get github.com/BOTChainLabs/agent-wallet-go@v0.1.0
```

```go
import "github.com/BOTChainLabs/agent-wallet-go/wallet"
```

本地与 `wallet-service` 联调时可 `replace` 到本目录；发布消费者必须依赖 git tag。

## 快速开始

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
    IdempotencyKey:  wallet.GenerateIdempotencyKey(), // 写操作必须由调用方传入
})
```

写操作（创建 / 自付部署 / 白名单 / 转账）**必须**带幂等键；缺省本地报错，SDK **不会**静默生成。

### 自付部署

```go
quote, err := client.GetDeploymentQuote(ctx, walletID)
// funding_required 时向 quote.AccountAddress 转入 ≥ recommended_deposit（最小单位十进制字符串）

dep, err := client.DeployWallet(ctx, walletID, deployIdempotencyKey) // 仅 header；body {}
if wallet.IsInsufficientGasBalance(err) {
    // 读 (*wallet.APIError).Quote → 充值 → 用同一个 deployIdempotencyKey 重试
}
w, err := client.WaitForDeployment(ctx, walletID, wallet.WaitOptions{
    UserOpHash: dep.UserOpHash,
})
```

`submission_unknown` / `DEPLOYMENT_SUBMISSION_UNAVAILABLE`：继续 `WaitForDeployment` 或原键重放，**不要**新开部署。`DEPLOYMENT_REJECTED`：换**新**幂等键。

### 错误分类

| 辅助函数 | 含义 |
| --- | --- |
| `wallet.IsRetryable(err)` | 503 / 5xx、`ErrRequestTimeout`（HTTP 超时）、`ErrWaitTimeout`；可退避后**原幂等键**或查结果。`context.Canceled` 不可重试 |
| `wallet.IsInsufficientGasBalance(err)` | 422，details 为完整报价 |
| `wallet.IsDeploymentInProgress(err)` | 409，有活跃部署；原部署键重放后等待 |
| `wallet.IsWalletAlreadyDeployed(err)` | 409，已部署；重新 GetWallet 后继续 |
| `wallet.IsSubmissionUnknown(err)` | 提交是否上链未确认 |

区分 `user_op_hash`（ERC-4337）与 `tx_hash`（链上交易）。

## 示例

```bash
cp .env.example .env   # 填入 WALLET_API_KEY
set -a && source .env && set +a
go run ./examples/self_funded_deploy
# 可选：TRANSFER_TO=0x... 继续白名单与转账
```

示例默认使用稳定的 `EXTERNAL_AGENT_ID` 与各步幂等键（见 `.env.example`），充值后重启会重放同一钱包 / 部署 / 转账，而不会新开第二份。若部署已提交但尚未 `DEPLOYED`，报价可能返回 `DEPLOYMENT_IN_PROGRESS`：示例会用同一 `DEPLOY_IDEMPOTENCY_KEY` 重放 `DeployWallet` 再等待。需要全新跑时改 `EXTERNAL_AGENT_ID`（及对应键）；`DEPLOYMENT_REJECTED` 后换 `DEPLOY_IDEMPOTENCY_KEY`。只打印充值地址与金额并轮询报价，**不内置链上转账私钥**。

## API 面

| 方法 | HTTP |
| --- | --- |
| `CreateWallet` | `POST /v1/wallets` |
| `GetWallet` | `GET /v1/wallets/{id}` → `WalletDetail` |
| `GetWalletByExternalID` | `GET /v1/wallets/by-external-id/...` |
| `GetDeploymentQuote` | `GET .../deployment-quote` |
| `DeployWallet` | `POST .../deployments` |
| `WaitForDeployment` | 轮询 `GetWallet`（可选兼查 UserOp） |
| `ListAllowlist` / `AddAllowlist` / `RemoveAllowlist` | allowlist |
| `Transfer` / `GetUserOperation` | 转账与查 Op |

不做：平台赞助 `provision` / `POST .../deploy`、AgentPay 六个支付接口。契约见 `wallet-service/docs/openapi/wallet-external.v1.yaml`（`0.1.0`）。

## 安全

- `WALLET_API_KEY` 只放后端环境变量 / 密钥系统，不要进浏览器或移动端。
- 示例用 `.env`（已 gitignore）；`.env.example` 只含变量名。
- 默认不把 API Key 写入日志。

## 测试

```bash
GOPROXY=off GOMODCACHE="$HOME/go/pkg/mod" go test ./... -count=1
```
