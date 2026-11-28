// Command self_funded_deploy walks the BOT Chain testnet (968) self-funded
// wallet path: create → quote → (manual top-up) → deploy → wait → allowlist →
// transfer → get UserOp.
//
// Required env: WALLET_BASE_URL, WALLET_API_KEY.
// Optional: CHAIN_ID (default 968), EXTERNAL_AGENT_ID, TRANSFER_TO, TRANSFER_AMOUNT,
// and the *_IDEMPOTENCY_KEY vars below.
//
// Defaults use a stable external_agent_id and fixed idempotency keys so a
// restart after funding (or a lost HTTP response) replays the same resources.
// Resume cases:
//   - DEPLOYING, or PREDICTED + quote DEPLOYMENT_IN_PROGRESS → replay DeployWallet
//   - WALLET_ALREADY_DEPLOYED from quote or deploy-key replay → re-get wallet
//
// Override EXTERNAL_AGENT_ID / keys when you need a fresh wallet. After
// DEPLOYMENT_REJECTED, set a new DEPLOY_IDEMPOTENCY_KEY.
//
// This example never takes an Owner private key. Funding is printed for a
// manual native transfer into account_address; readiness is detected by re-quoting.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/BOTChainLabs/agent-wallet-go/wallet"
)

const (
	defaultExternalAgentID = "sdk_demo_self_funded_968"
	defaultCreateKey       = "idem-create-sdk-demo-self-funded-968"
	defaultDeployKey       = "idem-deploy-sdk-demo-self-funded-968"
	defaultAllowlistKey    = "idem-allowlist-sdk-demo-self-funded-968"
	defaultTransferKey     = "idem-transfer-sdk-demo-self-funded-968"
)

func main() {
	baseURL := envOr("WALLET_BASE_URL", "https://wallet-api.bohr.life")
	apiKey := strings.TrimSpace(os.Getenv("WALLET_API_KEY"))
	if apiKey == "" {
		log.Fatal("WALLET_API_KEY is required (project API key; server-side only)")
	}
	chainID, _ := strconv.ParseInt(envOr("CHAIN_ID", "968"), 10, 64)
	externalID := envOr("EXTERNAL_AGENT_ID", defaultExternalAgentID)
	transferTo := strings.TrimSpace(os.Getenv("TRANSFER_TO"))
	transferAmount := envOr("TRANSFER_AMOUNT", "1000000000000000") // 0.001 BOT

	createKey := envOr("CREATE_IDEMPOTENCY_KEY", defaultCreateKey)
	deployKey := envOr("DEPLOY_IDEMPOTENCY_KEY", defaultDeployKey)
	allowlistKey := envOr("ALLOWLIST_IDEMPOTENCY_KEY", defaultAllowlistKey)
	transferKey := envOr("TRANSFER_IDEMPOTENCY_KEY", defaultTransferKey)

	fmt.Println("resume with the same env (defaults are stable across restarts):")
	fmt.Printf("  EXTERNAL_AGENT_ID=%s\n", externalID)
	fmt.Printf("  CREATE_IDEMPOTENCY_KEY=%s\n", createKey)
	fmt.Printf("  DEPLOY_IDEMPOTENCY_KEY=%s\n", deployKey)
	fmt.Printf("  ALLOWLIST_IDEMPOTENCY_KEY=%s\n", allowlistKey)
	fmt.Printf("  TRANSFER_IDEMPOTENCY_KEY=%s\n", transferKey)

	client, err := wallet.New(wallet.Config{BaseURL: baseURL, APIKey: apiKey})
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()

	created, err := client.CreateWallet(ctx, wallet.CreateWalletInput{
		ExternalAgentID: externalID,
		ChainID:         chainID,
		IdempotencyKey:  createKey,
	})
	if err != nil {
		log.Fatalf("CreateWallet: %v", err)
	}
	w := created.Wallet
	fmt.Printf("wallet_id=%s account=%s replayed=%v deployment_status=%s\n",
		w.WalletID, w.AccountAddress, created.Replayed, w.DeploymentStatus)

	if w.DeploymentStatus != wallet.DeploymentStatusDeployed {
		deployment, alreadyDeployed, err := ensureDeployment(ctx, client, w, deployKey)
		// Cover quote, funding wait, and deploy-key replay: if the wallet finished
		// deploying under another path / before this key was bound, re-get and continue.
		if wallet.IsWalletAlreadyDeployed(err) {
			alreadyDeployed = true
			err = nil
		}
		if err != nil {
			log.Fatal(err)
		}
		if alreadyDeployed {
			detail, err := client.GetWallet(ctx, w.WalletID)
			if err != nil {
				log.Fatalf("GetWallet after WALLET_ALREADY_DEPLOYED: %v", err)
			}
			if detail.DeploymentStatus != wallet.DeploymentStatusDeployed {
				log.Fatalf("server said already deployed but wallet status is %s", detail.DeploymentStatus)
			}
			w = detail.Wallet
			fmt.Println("wallet is DEPLOYED (snapshot/key lag) — skip deploy/wait")
		} else {
			fmt.Printf("deploy user_op_hash=%s status=%s submission_unknown=%v\n",
				deployment.UserOpHash, deployment.Status, deployment.SubmissionUnknown)

			deployed, err := client.WaitForDeployment(ctx, w.WalletID, wallet.WaitOptions{
				UserOpHash:   deployment.UserOpHash,
				Timeout:      10 * time.Minute,
				PollInterval: 3 * time.Second,
			})
			if err != nil {
				log.Fatalf("WaitForDeployment: %v", err)
			}
			w = deployed
		}
	} else {
		fmt.Println("wallet already DEPLOYED; skip quote/deploy")
	}
	fmt.Printf("DEPLOYED wallet_id=%s\n", w.WalletID)

	if transferTo == "" {
		fmt.Println("TRANSFER_TO unset — skip allowlist/transfer. Set TRANSFER_TO to continue.")
		return
	}

	entry, err := client.AddAllowlist(ctx, w.WalletID, wallet.AllowlistInput{
		Address:        transferTo,
		AllowedActions: "TRANSFER",
		CreatedBy:      "self_funded_deploy_example",
		IdempotencyKey: allowlistKey,
	})
	if err != nil {
		log.Fatalf("AddAllowlist: %v", err)
	}
	fmt.Printf("allowlist entry_id=%s\n", entry.EntryID)

	op, err := client.Transfer(ctx, w.WalletID, wallet.TransferInput{
		Receiver:       transferTo,
		TokenAddress:   wallet.TokenBOTNative,
		Amount:         transferAmount,
		RequestSource:  wallet.RequestSourceAPI,
		IdempotencyKey: transferKey,
	})
	if err != nil {
		log.Fatalf("Transfer: %v", err)
	}
	fmt.Printf("transfer user_op_hash=%s status=%s\n", op.UserOpHash, op.Status)

	got, err := client.GetUserOperation(ctx, op.UserOpHash)
	if err != nil {
		log.Fatalf("GetUserOperation: %v", err)
	}
	fmt.Printf("user_op status=%s tx_hash=%v\n", got.Status, got.TxHash)
}

// ensureDeployment quotes+funds when needed, or resumes an in-flight deploy.
// alreadyDeployed is true when the server reports WALLET_ALREADY_DEPLOYED (create
// snapshot may still show PREDICTED); caller should re-get the wallet and continue.
func ensureDeployment(ctx context.Context, client *wallet.Client, w wallet.Wallet, deployKey string) (wallet.AccountFundedDeployment, bool, error) {
	if w.DeploymentStatus == wallet.DeploymentStatusDeploying {
		fmt.Println("deployment_status=DEPLOYING; replaying DeployWallet with the same idempotency key")
		dep, err := deployWithKey(ctx, client, w.WalletID, deployKey)
		return dep, false, err
	}

	for {
		if err := ctx.Err(); err != nil {
			return wallet.AccountFundedDeployment{}, false, err
		}

		quote, err := client.GetDeploymentQuote(ctx, w.WalletID)
		if wallet.IsWalletAlreadyDeployed(err) {
			fmt.Println("quote: WALLET_ALREADY_DEPLOYED; will re-get wallet")
			return wallet.AccountFundedDeployment{}, true, nil
		}
		if wallet.IsDeploymentInProgress(err) {
			fmt.Println("quote: DEPLOYMENT_IN_PROGRESS; replaying DeployWallet with the same idempotency key")
			dep, err := deployWithKey(ctx, client, w.WalletID, deployKey)
			return dep, false, err
		}
		if err != nil {
			if wallet.IsRetryable(err) {
				fmt.Printf("quote transient error (%v); waiting then retrying\n", err)
				if err := sleep(ctx, 2*time.Second); err != nil {
					return wallet.AccountFundedDeployment{}, false, err
				}
				continue
			}
			return wallet.AccountFundedDeployment{}, false, err
		}

		if quote.FundingRequired {
			fmt.Printf("funding required — send ≥ %s (smallest units) to %s ; quote expires %s\n",
				quote.RecommendedDeposit, quote.AccountAddress, quote.ExpiresAt.Format(time.RFC3339))
			funded, err := waitUntilFunded(ctx, client, w.WalletID)
			if wallet.IsWalletAlreadyDeployed(err) {
				fmt.Println("funding wait: WALLET_ALREADY_DEPLOYED; will re-get wallet")
				return wallet.AccountFundedDeployment{}, true, nil
			}
			if wallet.IsDeploymentInProgress(err) {
				fmt.Println("funding wait hit DEPLOYMENT_IN_PROGRESS; replaying DeployWallet")
				dep, err := deployWithKey(ctx, client, w.WalletID, deployKey)
				return dep, false, err
			}
			if err != nil {
				return wallet.AccountFundedDeployment{}, false, err
			}
			quote = funded
		}
		fmt.Printf("funded current_balance=%s required=%s\n", quote.CurrentBalance, quote.RequiredBalance)
		dep, err := deployWithKey(ctx, client, w.WalletID, deployKey)
		if wallet.IsWalletAlreadyDeployed(err) {
			fmt.Println("deploy: WALLET_ALREADY_DEPLOYED; will re-get wallet")
			return wallet.AccountFundedDeployment{}, true, nil
		}
		return dep, false, err
	}
}

func deployWithKey(ctx context.Context, client *wallet.Client, walletID, deployKey string) (wallet.AccountFundedDeployment, error) {
	for {
		if err := ctx.Err(); err != nil {
			return wallet.AccountFundedDeployment{}, err
		}
		deployment, err := client.DeployWallet(ctx, walletID, deployKey)
		if err == nil {
			return deployment, nil
		}
		if wallet.IsWalletAlreadyDeployed(err) {
			return wallet.AccountFundedDeployment{}, err
		}
		if wallet.IsInsufficientGasBalance(err) {
			var api *wallet.APIError
			if errors.As(err, &api) && api.Quote != nil {
				fmt.Printf("still underfunded (need ~%s); top up and retrying with the SAME idempotency key\n",
					api.Quote.RecommendedDeposit)
			} else {
				fmt.Println("still underfunded; top up and retrying with the SAME idempotency key")
			}
			if _, err := waitUntilFunded(ctx, client, walletID); err != nil {
				if wallet.IsDeploymentInProgress(err) {
					continue
				}
				return wallet.AccountFundedDeployment{}, err
			}
			continue
		}
		if wallet.IsRetryable(err) {
			fmt.Printf("transient deploy error (%v); retrying same key after short wait\n", err)
			if err := sleep(ctx, 3*time.Second); err != nil {
				return wallet.AccountFundedDeployment{}, err
			}
			continue
		}
		return wallet.AccountFundedDeployment{}, fmt.Errorf("%w (on DEPLOYMENT_REJECTED set a new DEPLOY_IDEMPOTENCY_KEY)", err)
	}
}

func waitUntilFunded(ctx context.Context, client *wallet.Client, walletID string) (wallet.DeploymentQuote, error) {
	for {
		if err := ctx.Err(); err != nil {
			return wallet.DeploymentQuote{}, err
		}
		quote, err := client.GetDeploymentQuote(ctx, walletID)
		if err != nil {
			if wallet.IsDeploymentInProgress(err) || wallet.IsWalletAlreadyDeployed(err) {
				return wallet.DeploymentQuote{}, err
			}
			if wallet.IsRetryable(err) {
				if err := sleep(ctx, 2*time.Second); err != nil {
					return wallet.DeploymentQuote{}, err
				}
				continue
			}
			return wallet.DeploymentQuote{}, err
		}
		if !quote.FundingRequired {
			return quote, nil
		}
		fmt.Printf("funding required — send ≥ %s (smallest units) to %s ; quote expires %s\n",
			quote.RecommendedDeposit, quote.AccountAddress, quote.ExpiresAt.Format(time.RFC3339))
		fmt.Println("waiting 15s then re-quoting (no private key in this example)...")
		if err := sleep(ctx, 15*time.Second); err != nil {
			return wallet.DeploymentQuote{}, err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
