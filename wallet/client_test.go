package wallet_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BOTChainLabs/agent-wallet-go/wallet"
)

func testConfig(baseURL, apiKey string) wallet.Config {
	return wallet.Config{BaseURL: baseURL, APIKey: apiKey, AllowHTTPLocalhost: true}
}

func TestNewRequiresConfig(t *testing.T) {
	t.Parallel()
	if _, err := wallet.New(wallet.Config{}); !errors.Is(err, wallet.ErrMissingBaseURL) {
		t.Fatalf("expected ErrMissingBaseURL, got %v", err)
	}
	if _, err := wallet.New(wallet.Config{BaseURL: "https://example.com"}); !errors.Is(err, wallet.ErrMissingAPIKey) {
		t.Fatalf("expected ErrMissingAPIKey, got %v", err)
	}
}

func TestNewBaseURLTransportPolicy(t *testing.T) {
	t.Parallel()
	if _, err := wallet.New(wallet.Config{BaseURL: "not-a-url", APIKey: "k"}); !errors.Is(err, wallet.ErrInvalidBaseURL) {
		t.Fatalf("relative: got %v", err)
	}
	if _, err := wallet.New(wallet.Config{BaseURL: "https://wallet.example/gateway?env=prod", APIKey: "k"}); !errors.Is(err, wallet.ErrInvalidBaseURL) {
		t.Fatalf("query string: got %v", err)
	}
	if _, err := wallet.New(wallet.Config{BaseURL: "https://wallet.example/gateway?", APIKey: "k"}); !errors.Is(err, wallet.ErrInvalidBaseURL) {
		t.Fatalf("empty query: got %v", err)
	}
	if _, err := wallet.New(wallet.Config{BaseURL: "http://wallet.example", APIKey: "k"}); !errors.Is(err, wallet.ErrInsecureBaseURL) {
		t.Fatalf("plain remote http: got %v", err)
	}
	if _, err := wallet.New(wallet.Config{BaseURL: "http://127.0.0.1:8085", APIKey: "k"}); !errors.Is(err, wallet.ErrInsecureBaseURL) {
		t.Fatalf("loopback http without flag: got %v", err)
	}
	if _, err := wallet.New(wallet.Config{
		BaseURL: "http://127.0.0.1:8085", APIKey: "k", AllowHTTPLocalhost: true,
	}); err != nil {
		t.Fatalf("loopback http with flag: %v", err)
	}
	if _, err := wallet.New(wallet.Config{
		BaseURL: "http://localhost:8085", APIKey: "k", AllowHTTPLocalhost: true,
	}); err != nil {
		t.Fatalf("localhost http with flag: %v", err)
	}
	if _, err := wallet.New(wallet.Config{BaseURL: "https://wallet-api.example", APIKey: "k"}); err != nil {
		t.Fatalf("https: %v", err)
	}
}

func TestRedirectBlockedBeforeNextHop(t *testing.T) {
	t.Parallel()
	var hop2Hits atomic.Int32
	hop2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hop2Hits.Add(1)
		if r.Header.Get("X-API-Key") != "" {
			t.Errorf("redirect hop must not receive X-API-Key")
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(hop2.Close)

	hop1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, hop2.URL+"/v1/wallets/wlt_1", http.StatusFound)
	}))
	t.Cleanup(hop1.Close)

	c, err := wallet.New(testConfig(hop1.URL, "secret-key"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.GetWallet(context.Background(), "wlt_1")
	if !errors.Is(err, wallet.ErrRedirectNotAllowed) {
		t.Fatalf("got %v, want ErrRedirectNotAllowed", err)
	}
	if hop2Hits.Load() != 0 {
		t.Fatalf("redirect hop received %d requests", hop2Hits.Load())
	}
}

func TestCreateWalletSuccessAndReplay(t *testing.T) {
	t.Parallel()
	var sawKeys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/wallets" || r.Method != http.MethodPost {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "test-key" {
			t.Fatalf("missing API key")
		}
		sawKeys = append(sawKeys, r.Header.Get("Idempotency-Key"))
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if req["external_agent_id"] != "agent_1" || int64(req["chain_id"].(float64)) != 968 {
			t.Fatalf("bad body: %s", body)
		}
		if _, ok := req["callback_url"]; ok {
			t.Fatalf("callback_url must not be sent: %s", body)
		}
		status := http.StatusAccepted
		replayed := false
		if len(sawKeys) > 1 {
			status = http.StatusOK
			replayed = true
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet": map[string]any{
				"wallet_id": "wlt_1", "project_id": "prj_1", "external_agent_id": "agent_1",
				"chain_id": 968, "owner_address": "0xOwner", "account_address": "0xAccount",
				"deployment_status": "PREDICTED", "deployment_gas_policy": "ACCOUNT_FUNDED",
				"status": "ACTIVE", "created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
			},
			"replayed": replayed,
			"next_action": map[string]any{
				"method": "GET", "path": "/v1/wallets/wlt_1/deployment-quote",
			},
		})
	}))
	t.Cleanup(srv.Close)

	c, err := wallet.New(testConfig(srv.URL, "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	in := wallet.CreateWalletInput{
		ExternalAgentID: "agent_1", ChainID: 968, IdempotencyKey: "idem-create-1",
	}
	first, err := c.CreateWallet(context.Background(), in)
	if err != nil || first.Replayed || first.Wallet.WalletID != "wlt_1" {
		t.Fatalf("first: %+v err=%v", first, err)
	}
	if first.NextAction == nil || first.NextAction.Path == "" {
		t.Fatalf("expected next_action")
	}
	second, err := c.CreateWallet(context.Background(), in)
	if err != nil || !second.Replayed || second.Wallet.WalletID != "wlt_1" {
		t.Fatalf("replay: %+v err=%v", second, err)
	}
	if sawKeys[0] != "idem-create-1" || sawKeys[1] != "idem-create-1" {
		t.Fatalf("keys=%v", sawKeys)
	}
}

func TestCreateWalletRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()
	c, err := wallet.New(wallet.Config{BaseURL: "https://example.com", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.CreateWallet(context.Background(), wallet.CreateWalletInput{
		ExternalAgentID: "a", ChainID: 968,
	})
	if !errors.Is(err, wallet.ErrMissingIdempotencyKey) {
		t.Fatalf("got %v", err)
	}
}

func TestGetWalletAndQuote(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/wallets/wlt_1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "project_id": "prj", "external_agent_id": "a",
			"chain_id": 968, "owner_address": "0x1", "account_address": "0x2",
			"deployment_status": "PREDICTED", "status": "ACTIVE",
			"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
			"chain": map[string]any{
				"chain_id": 968, "account_impl": "0ximpl", "account_factory": "0xf",
				"entry_point": "0xe", "kernel_version": "0.3.1", "validator_address": "0xv", "salt": "0x0",
			},
			"balance": map[string]any{"native": "0", "unavailable": ""},
		})
	})
	mux.HandleFunc("/v1/wallets/wlt_1/deployment-quote", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"chain_id": 968, "account_address": "0x2",
			"current_balance": "0", "required_balance": "120000000000000",
			"recommended_deposit": "138000000000000", "funding_required": true,
			"expires_at": "2026-11-27T15:22:00Z",
		})
	})
	mux.HandleFunc("/v1/wallets/by-external-id/968/agent_1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "project_id": "prj", "external_agent_id": "agent_1",
			"chain_id": 968, "owner_address": "0x1", "account_address": "0x2",
			"deployment_status": "PREDICTED", "status": "ACTIVE",
			"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c, err := wallet.New(testConfig(srv.URL, "k"))
	if err != nil {
		t.Fatal(err)
	}
	detail, err := c.GetWallet(context.Background(), "wlt_1")
	if err != nil || detail.WalletID != "wlt_1" || detail.Chain.EntryPoint == "" {
		t.Fatalf("get: %+v err=%v", detail, err)
	}
	quote, err := c.GetDeploymentQuote(context.Background(), "wlt_1")
	if err != nil || !quote.FundingRequired || quote.RecommendedDeposit != "138000000000000" {
		t.Fatalf("quote: %+v err=%v", quote, err)
	}
	w, err := c.GetWalletByExternalID(context.Background(), 968, "agent_1")
	if err != nil || w.WalletID != "wlt_1" {
		t.Fatalf("by-ext: %+v err=%v", w, err)
	}
}

func TestDeployInsufficientGasBalance(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Idempotency-Key") != "idem-deploy" {
			t.Fatalf("missing idempotency")
		}
		raw, _ := io.ReadAll(r.Body)
		if strings.TrimSpace(string(raw)) != "{}" {
			t.Fatalf("body=%q", raw)
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error_code":    "INSUFFICIENT_GAS_BALANCE",
			"error_message": "underfunded",
			"details": map[string]any{
				"chain_id": 968, "account_address": "0xabc",
				"current_balance": "0", "required_balance": "100",
				"recommended_deposit": "115", "funding_required": true,
				"expires_at": "2026-11-27T15:22:00Z",
			},
		})
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.DeployWallet(context.Background(), "wlt_1", "idem-deploy")
	if !wallet.IsInsufficientGasBalance(err) {
		t.Fatalf("expected insufficient gas, got %v", err)
	}
	var api *wallet.APIError
	if !errors.As(err, &api) || api.Quote == nil || api.Quote.RecommendedDeposit != "115" {
		t.Fatalf("quote on error: %+v", api)
	}
	if wallet.IsRetryable(err) {
		t.Fatalf("insufficient gas must not be retryable without top-up semantics")
	}
}

func TestDeployReplaySameUserOpHash(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "chain_id": 968, "user_op_hash": "0xdead",
			"status": "SUBMITTED", "deployment_status": "DEPLOYING",
		})
	}))
	t.Cleanup(srv.Close)
	c, _ := wallet.New(testConfig(srv.URL, "k"))
	first, err := c.DeployWallet(context.Background(), "wlt_1", "same-key")
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.DeployWallet(context.Background(), "wlt_1", "same-key")
	if err != nil || first.UserOpHash != second.UserOpHash {
		t.Fatalf("replay hash mismatch %q vs %q err=%v", first.UserOpHash, second.UserOpHash, err)
	}
}

func TestDeploySubmissionUnknown(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error_code":    "DEPLOYMENT_SUBMISSION_UNAVAILABLE",
			"error_message": "unknown",
			"details": map[string]any{
				"wallet_id": "wlt_1", "chain_id": 968, "user_op_hash": "0xabc",
				"status": "SIGNED", "deployment_status": "PREDICTED", "submission_unknown": true,
			},
		})
	}))
	t.Cleanup(srv.Close)
	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.DeployWallet(context.Background(), "wlt_1", "k1")
	if !wallet.IsRetryable(err) || !wallet.IsSubmissionUnknown(err) {
		t.Fatalf("expected retryable submission_unknown, got %v", err)
	}
}

func TestDeployRejectedNotSameKeyRecoverable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error_code": "DEPLOYMENT_REJECTED", "error_message": "bundler rejected",
		})
	}))
	t.Cleanup(srv.Close)
	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.DeployWallet(context.Background(), "wlt_1", "k1")
	var api *wallet.APIError
	if !errors.As(err, &api) || api.ErrorCode != wallet.CodeDeploymentRejected {
		t.Fatalf("got %v", err)
	}
	if wallet.IsRetryable(err) {
		t.Fatalf("DEPLOYMENT_REJECTED must not be IsRetryable")
	}
}

func TestWaitForDeployment(t *testing.T) {
	t.Parallel()
	var n int
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/wallets/wlt_1", func(w http.ResponseWriter, r *http.Request) {
		n++
		status := "DEPLOYING"
		if n >= 2 {
			status = "DEPLOYED"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "project_id": "prj", "external_agent_id": "a",
			"chain_id": 968, "owner_address": "0x1", "account_address": "0x2",
			"deployment_status": status, "status": "ACTIVE",
			"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
			"chain": map[string]any{
				"chain_id": 968, "account_impl": "x", "account_factory": "x",
				"entry_point": "x", "kernel_version": "x", "validator_address": "x", "salt": "0",
			},
			"balance": map[string]any{},
		})
	})
	mux.HandleFunc("/v1/user-operations/0xop", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_op_hash": "0xop", "wallet_id": "wlt_1", "chain_id": 968,
			"op_type": "DEPLOY", "status": "SUBMITTED", "sender": "0x2",
			"attempt": 1, "submission_unknown": true,
			"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	got, err := c.WaitForDeployment(context.Background(), "wlt_1", wallet.WaitOptions{
		UserOpHash: "0xop", PollInterval: 10 * time.Millisecond, Timeout: time.Second,
	})
	if err != nil || got.DeploymentStatus != wallet.DeploymentStatusDeployed {
		t.Fatalf("wait: %+v err=%v", got, err)
	}
}

func TestWaitForDeploymentTimeoutBoundsPollInterval(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "project_id": "prj", "external_agent_id": "a",
			"chain_id": 968, "owner_address": "0x1", "account_address": "0x2",
			"deployment_status": "DEPLOYING", "status": "ACTIVE",
			"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
			"chain": map[string]any{
				"chain_id": 968, "account_impl": "x", "account_factory": "x",
				"entry_point": "x", "kernel_version": "x", "validator_address": "x", "salt": "0",
			},
			"balance": map[string]any{},
		})
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	start := time.Now()
	_, err := c.WaitForDeployment(context.Background(), "wlt_1", wallet.WaitOptions{
		Timeout: 100 * time.Millisecond, PollInterval: 30 * time.Second,
	})
	elapsed := time.Since(start)
	if !errors.Is(err, wallet.ErrWaitTimeout) {
		t.Fatalf("got %v, want ErrWaitTimeout", err)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("wait slept for poll interval instead of respecting Timeout: %s", elapsed)
	}
}

func TestWaitForDeploymentParentCancel(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "project_id": "prj", "external_agent_id": "a",
			"chain_id": 968, "owner_address": "0x1", "account_address": "0x2",
			"deployment_status": "DEPLOYING", "status": "ACTIVE",
			"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
			"chain": map[string]any{
				"chain_id": 968, "account_impl": "x", "account_factory": "x",
				"entry_point": "x", "kernel_version": "x", "validator_address": "x", "salt": "0",
			},
			"balance": map[string]any{},
		})
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.WaitForDeployment(ctx, "wlt_1", wallet.WaitOptions{
		Timeout: time.Minute, PollInterval: time.Millisecond,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestAllowlistTransferUserOp(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/wallets/wlt_1/allowlist", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"entries": []map[string]any{{
					"entry_id": "al_1", "wallet_id": "wlt_1", "chain_id": 968,
					"address":         "0xReceiver00000000000000000000000000000001",
					"allowed_actions": "TRANSFER", "status": "ACTIVE", "created_by": "demo",
					"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
				}},
			})
		case http.MethodPost:
			if r.Header.Get("Idempotency-Key") == "" {
				t.Fatal("missing idempotency on allowlist")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"entry_id": "al_1", "wallet_id": "wlt_1", "chain_id": 968,
				"address":         "0xReceiver00000000000000000000000000000001",
				"allowed_actions": "TRANSFER", "status": "ACTIVE", "created_by": "demo",
				"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
			})
		default:
			t.Fatalf("method %s", r.Method)
		}
	})
	mux.HandleFunc("/v1/wallets/wlt_1/allowlist/al_1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Fatalf("method %s", r.Method)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"entry_id": "al_1", "wallet_id": "wlt_1", "chain_id": 968,
			"address":         "0xReceiver00000000000000000000000000000001",
			"allowed_actions": "TRANSFER", "status": "REVOKED", "created_by": "demo",
			"created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
		})
	})
	mux.HandleFunc("/v1/wallets/wlt_1/transfers", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_op_hash": "0xtransfer", "wallet_id": "wlt_1", "chain_id": 968,
			"op_type": "TRANSFER", "status": "SUBMITTED", "sender": "0x2",
			"attempt": 1, "created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
		})
	})
	mux.HandleFunc("/v1/user-operations/0xtransfer", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_op_hash": "0xtransfer", "wallet_id": "wlt_1", "chain_id": 968,
			"op_type": "TRANSFER", "status": "SUCCEEDED", "sender": "0x2",
			"attempt": 1, "created_at": "2026-11-27T00:00:00Z", "updated_at": "2026-11-27T00:00:00Z",
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, _ := wallet.New(testConfig(srv.URL, "k"))

	entry, err := c.AddAllowlist(context.Background(), "wlt_1", wallet.AllowlistInput{
		Address:   "0xReceiver00000000000000000000000000000001",
		CreatedBy: "demo", AllowedActions: "TRANSFER", IdempotencyKey: "idem-al",
	})
	if err != nil || entry.EntryID != "al_1" {
		t.Fatalf("add: %+v err=%v", entry, err)
	}
	list, err := c.ListAllowlist(context.Background(), "wlt_1")
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v err=%v", list, err)
	}
	op, err := c.Transfer(context.Background(), "wlt_1", wallet.TransferInput{
		Receiver:     "0xReceiver00000000000000000000000000000001",
		TokenAddress: wallet.TokenBOTNative, Amount: "1000",
		RequestSource: wallet.RequestSourceAPI, IdempotencyKey: "idem-tx",
	})
	if err != nil || op.UserOpHash != "0xtransfer" {
		t.Fatalf("transfer: %+v err=%v", op, err)
	}
	got, err := c.GetUserOperation(context.Background(), "0xtransfer")
	if err != nil || got.Status != wallet.UserOpStatusSucceeded {
		t.Fatalf("get op: %+v err=%v", got, err)
	}
	if err := c.RemoveAllowlist(context.Background(), "wlt_1", "al_1"); err != nil {
		t.Fatal(err)
	}
}

func TestGenerateIdempotencyKey(t *testing.T) {
	t.Parallel()
	a := wallet.GenerateIdempotencyKey()
	b := wallet.GenerateIdempotencyKey()
	if a == "" || a == b || len(a) > 128 {
		t.Fatalf("bad keys %q %q", a, b)
	}
}

func TestIsDeploymentInProgress(t *testing.T) {
	t.Parallel()
	err := &wallet.APIError{Status: 409, ErrorCode: wallet.CodeDeploymentInProgress, ErrorMessage: "in progress"}
	if !wallet.IsDeploymentInProgress(err) || wallet.IsRetryable(err) {
		t.Fatalf("unexpected classification for %v", err)
	}
}

func TestIsWalletAlreadyDeployed(t *testing.T) {
	t.Parallel()
	err := &wallet.APIError{Status: 409, ErrorCode: wallet.CodeWalletAlreadyDeployed, ErrorMessage: "deployed"}
	if !wallet.IsWalletAlreadyDeployed(err) || wallet.IsRetryable(err) {
		t.Fatalf("unexpected classification for %v", err)
	}
}

func TestIsRetryableCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status int
		code   string
		want   bool
	}{
		{503, wallet.CodeDeploymentEstimateUnavailable, true},
		{503, wallet.CodeDeploymentSubmissionUnavailable, true},
		{500, wallet.CodeInternalError, true},
		{404, wallet.CodeNotFound, false},
		{422, wallet.CodeDeploymentRejected, false},
		{422, wallet.CodeInsufficientGasBalance, false},
		{401, wallet.CodeProjectAuthRequired, false},
	}
	for _, tc := range cases {
		err := &wallet.APIError{Status: tc.status, ErrorCode: tc.code, ErrorMessage: "x"}
		if wallet.IsRetryable(err) != tc.want {
			t.Fatalf("%s: got %v want %v", tc.code, wallet.IsRetryable(err), tc.want)
		}
	}
	if !wallet.IsRetryable(&wallet.APIError{Status: 502, ErrorMessage: "bad gateway"}) {
		t.Fatal("5xx should be retryable")
	}
	if !wallet.IsRetryable(wallet.ErrRequestTimeout) {
		t.Fatal("ErrRequestTimeout should be retryable (same idempotency key)")
	}
	if !wallet.IsRetryable(wallet.ErrWaitTimeout) {
		t.Fatal("ErrWaitTimeout should be retryable")
	}
	if wallet.IsRetryable(context.Canceled) {
		t.Fatal("context.Canceled must not be retryable")
	}
}

func TestDeployHTTPTimeoutThenSameKeyReplay(t *testing.T) {
	t.Parallel()
	const (
		wantKey  = "idem-timeout-recover"
		wantHash = "0xsubmitted-under-timeout"
	)
	var (
		mu       sync.Mutex
		byKey    = map[string]string{}
		n        atomic.Int32
		firstKey string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			http.Error(w, `{"error_code":"INVALID_REQUEST","error_message":"missing Idempotency-Key"}`, http.StatusBadRequest)
			return
		}
		switch n.Add(1) {
		case 1:
			// Server accepted the deploy under this key, but the client never
			// sees the body (simulates request timeout after submit).
			mu.Lock()
			byKey[key] = wantHash
			firstKey = key
			mu.Unlock()
			time.Sleep(250 * time.Millisecond) // exceed client Timeout
			return
		default:
			mu.Lock()
			hash, ok := byKey[key]
			mu.Unlock()
			if !ok {
				http.Error(w, `{"error_code":"NOT_FOUND","error_message":"unknown idempotency key"}`, http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"wallet_id": "wlt_1", "chain_id": 968, "user_op_hash": hash,
				"status": "SUBMITTED", "deployment_status": "DEPLOYING",
			})
		}
	}))
	t.Cleanup(srv.Close)

	c, err := wallet.New(wallet.Config{
		BaseURL:            srv.URL,
		APIKey:             "k",
		DefaultTimeout:     40 * time.Millisecond,
		AllowHTTPLocalhost: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.DeployWallet(context.Background(), "wlt_1", wantKey)
	if !errors.Is(err, wallet.ErrRequestTimeout) || !wallet.IsRetryable(err) {
		t.Fatalf("first deploy: %v (want ErrRequestTimeout retryable)", err)
	}
	mu.Lock()
	if firstKey != wantKey || byKey[wantKey] != wantHash {
		mu.Unlock()
		t.Fatalf("first request did not submit under key %q: firstKey=%q store=%v", wantKey, firstKey, byKey)
	}
	mu.Unlock()

	second, err := c.DeployWallet(context.Background(), "wlt_1", wantKey)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if second.UserOpHash != wantHash {
		t.Fatalf("replay user_op_hash=%q want %q (same key must recover first submission)", second.UserOpHash, wantHash)
	}
}

func TestGetAuthMode(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/wallets/wlt_1/auth-mode" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "test-key" {
			t.Fatalf("missing API key")
		}
		if r.Header.Get("Idempotency-Key") != "" {
			t.Fatalf("GET must not send Idempotency-Key")
		}
		assertAllowedHeaders(t, r)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "auth_mode": "LEGACY",
			"auth_mode_source": "MIGRATION", "updated_at": nil, "replayed": false,
		})
	}))
	t.Cleanup(srv.Close)

	c, err := wallet.New(testConfig(srv.URL, "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	view, err := c.GetAuthMode(context.Background(), "wlt_1")
	if err != nil {
		t.Fatal(err)
	}
	if view.WalletID != "wlt_1" || view.AuthMode != wallet.AuthModeLegacy || view.AuthModeSource != wallet.AuthModeSourceMigration {
		t.Fatalf("unexpected view: %+v", view)
	}
	if view.UpdatedAt != nil || view.Replayed {
		t.Fatalf("migration null updated_at / replayed: %+v", view)
	}
}

func TestSetAuthModeUpgradeAndReplay(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/v1/wallets/wlt_1/auth-mode" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "test-key" {
			t.Fatalf("missing API key")
		}
		if r.Header.Get("Idempotency-Key") != "idem-auth-1" {
			t.Fatalf("idempotency=%q", r.Header.Get("Idempotency-Key"))
		}
		assertAllowedHeaders(t, r)
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if req["auth_mode"] != "AGENT_AUTH_REQUIRED" || req["reason"] != "enable for auth binding" {
			t.Fatalf("bad body: %s", body)
		}
		if _, ok := req["confirmation"]; ok {
			t.Fatalf("upgrade must omit confirmation: %s", body)
		}
		n := hits.Add(1)
		replayed := n > 1
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "auth_mode": "AGENT_AUTH_REQUIRED",
			"auth_mode_source": "MANUAL", "updated_at": "2026-03-15T10:00:00Z",
			"replayed": replayed,
		})
	}))
	t.Cleanup(srv.Close)

	c, err := wallet.New(testConfig(srv.URL, "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	in := wallet.SetAuthModeInput{
		WalletID: "wlt_1", AuthMode: wallet.AuthModeAgentAuthRequired,
		Reason: "enable for auth binding", IdempotencyKey: "idem-auth-1",
	}
	first, err := c.SetAuthMode(context.Background(), in)
	if err != nil || first.Replayed || first.AuthMode != wallet.AuthModeAgentAuthRequired {
		t.Fatalf("first: %+v err=%v", first, err)
	}
	if first.UpdatedAt == nil || first.AuthModeSource != wallet.AuthModeSourceManual {
		t.Fatalf("first meta: %+v", first)
	}
	second, err := c.SetAuthMode(context.Background(), in)
	if err != nil || !second.Replayed || second.AuthMode != wallet.AuthModeAgentAuthRequired {
		t.Fatalf("replay: %+v err=%v", second, err)
	}
}

func TestSetAuthModeDowngradeConfirmation(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if req["auth_mode"] != "LEGACY" || req["confirmation"] != wallet.AuthModeDowngradeConfirm {
			t.Fatalf("downgrade body: %s", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_id": "wlt_1", "auth_mode": "LEGACY",
			"auth_mode_source": "MANUAL", "updated_at": "2026-03-15T11:00:00Z",
			"replayed": false,
		})
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	view, err := c.SetAuthMode(context.Background(), wallet.SetAuthModeInput{
		WalletID: "wlt_1", AuthMode: wallet.AuthModeLegacy,
		Reason: "exit agent auth", Confirmation: wallet.AuthModeDowngradeConfirm,
		IdempotencyKey: "idem-down",
	})
	if err != nil || view.AuthMode != wallet.AuthModeLegacy {
		t.Fatalf("got %+v err=%v", view, err)
	}
}

func TestSetAuthModeRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.SetAuthMode(context.Background(), wallet.SetAuthModeInput{
		WalletID: "wlt_1", AuthMode: wallet.AuthModeAgentAuthRequired, Reason: "x",
	})
	if !errors.Is(err, wallet.ErrMissingIdempotencyKey) {
		t.Fatalf("got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("HTTP must not run when idempotency key missing")
	}
}

func TestSetAuthModeAPIErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		code   string
	}{
		{"unauthorized", http.StatusUnauthorized, wallet.CodeProjectAuthRequired},
		{"not_found", http.StatusNotFound, wallet.CodeNotFound},
		{"conflict", http.StatusConflict, "AUTH_MODE_DOWNGRADE_BLOCKED"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error_code": tc.code, "error_message": tc.name,
				})
			}))
			t.Cleanup(srv.Close)
			c, _ := wallet.New(testConfig(srv.URL, "k"))
			_, err := c.SetAuthMode(context.Background(), wallet.SetAuthModeInput{
				WalletID: "wlt_1", AuthMode: wallet.AuthModeAgentAuthRequired,
				Reason: "x", IdempotencyKey: "idem",
			})
			var api *wallet.APIError
			if !errors.As(err, &api) || api.Status != tc.status || api.ErrorCode != tc.code {
				t.Fatalf("got %v", err)
			}
			if wallet.IsRetryable(err) {
				t.Fatalf("%s must not be retryable", tc.code)
			}
		})
	}
}

func TestCreateResourceControlAssertionSuccessAndReplay(t *testing.T) {
	t.Parallel()
	const assertion = "eyJhbGciOiJFUzI1NiJ9.assertion.sig"
	// asset must be a lowercase 0x-prefixed 20-byte address (wallet-service NormalizeChallengeResource).
	const asset = "0x75edc9335175fc0552d51d48439f229c10420fe3"
	resource := json.RawMessage(`{"resource_type":"WALLET_ACCOUNT","network":"eip155:968","asset":"` + asset + `","wallet_id":"wlt_1"}`)
	grant := json.RawMessage(`{"action_type":"X402_PAYMENT","services":[{"service_id":"svc","config_version":1}]}`)
	limits := json.RawMessage(`{"per_action_limit":"100","daily_limit":"1000","lifetime_limit":"10000","max_inflight_units":"50","max_inflight_count":3}`)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/auth-resource-control-assertions" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "test-key" {
			t.Fatalf("missing API key")
		}
		if r.Header.Get("Idempotency-Key") != "idem-assert-1" {
			t.Fatalf("idempotency=%q", r.Header.Get("Idempotency-Key"))
		}
		assertAllowedHeaders(t, r)
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if req["challenge_token"] != "chal_token" {
			t.Fatalf("bad challenge: %s", body)
		}
		if len(req) != 4 {
			t.Fatalf("body must have exactly 4 fields: %s", body)
		}
		for _, k := range []string{"challenge_token", "resource", "grant", "grant_limits"} {
			if _, ok := req[k]; !ok {
				t.Fatalf("missing %s in %s", k, body)
			}
		}
		res, _ := req["resource"].(map[string]any)
		if res["asset"] != asset || res["resource_type"] != "WALLET_ACCOUNT" || res["wallet_id"] != "wlt_1" {
			t.Fatalf("resource must match challenge fixture: %v", res)
		}
		if _, hasPayer := res["payer"]; hasPayer {
			t.Fatalf("WALLET_ACCOUNT must omit payer: %v", res)
		}
		n := hits.Add(1)
		status := http.StatusCreated
		replayed := false
		if n > 1 {
			status = http.StatusOK
			replayed = true
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource_control_assertion": assertion,
			"resource":                   json.RawMessage(resource),
			"grant":                      json.RawMessage(grant),
			"grant_limits":               json.RawMessage(limits),
			"expires_at":                 "2026-03-15T12:00:00Z",
			"replayed":                   replayed,
		})
	}))
	t.Cleanup(srv.Close)

	c, err := wallet.New(testConfig(srv.URL, "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	in := wallet.CreateResourceControlAssertionInput{
		ChallengeToken: "chal_token",
		Resource:       resource,
		Grant:          grant,
		GrantLimits:    limits,
		IdempotencyKey: "idem-assert-1",
	}
	first, err := c.CreateResourceControlAssertion(context.Background(), in)
	if err != nil || first.Replayed || first.ResourceControlAssertion != assertion {
		t.Fatalf("first: %+v err=%v", first, err)
	}
	if first.ExpiresAt.IsZero() {
		t.Fatalf("expected expires_at")
	}
	second, err := c.CreateResourceControlAssertion(context.Background(), in)
	if err != nil || !second.Replayed || second.ResourceControlAssertion != assertion {
		t.Fatalf("replay: %+v err=%v", second, err)
	}
}

func TestCreateWalletExitAssertionSuccessAndReplay(t *testing.T) {
	t.Parallel()
	const assertion = "eyJhbGciOiJFZERTQSJ9.exit.sig"
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/auth-wallet-exit-assertions" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Idempotency-Key") != "idem-exit-1" {
			t.Fatalf("idempotency=%q", r.Header.Get("Idempotency-Key"))
		}
		assertAllowedHeaders(t, r)
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if req["wallet_id"] != "wlt_1" || req["auth_project_id"] != "aprj_1" {
			t.Fatalf("body=%s", body)
		}
		n := hits.Add(1)
		status := http.StatusCreated
		replayed := false
		if n > 1 {
			status = http.StatusOK
			replayed = true
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"wallet_exit_assertion": assertion,
			"wallet_id":             "wlt_1",
			"wallet_project_id":     "wprj_1",
			"auth_project_id":       "aprj_1",
			"purpose":               "DISABLE_AGENT_AUTH",
			"expires_at":            "2026-03-17T12:05:00Z",
			"replayed":              replayed,
		})
	}))
	t.Cleanup(srv.Close)

	c, err := wallet.New(testConfig(srv.URL, "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	in := wallet.CreateWalletExitAssertionInput{
		WalletID: "wlt_1", AuthProjectID: "aprj_1", IdempotencyKey: "idem-exit-1",
	}
	first, err := c.CreateWalletExitAssertion(context.Background(), in)
	if err != nil || first.Replayed || first.WalletExitAssertion != assertion {
		t.Fatalf("first: %+v err=%v", first, err)
	}
	second, err := c.CreateWalletExitAssertion(context.Background(), in)
	if err != nil || !second.Replayed || second.WalletExitAssertion != assertion {
		t.Fatalf("replay: %+v err=%v", second, err)
	}
}

func TestCreateResourceControlAssertionIdempotencyConflict(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error_code":    wallet.CodeIdempotencyKeyConflicts,
			"error_message": "same key different body",
		})
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.CreateResourceControlAssertion(context.Background(), wallet.CreateResourceControlAssertionInput{
		ChallengeToken: "chal", Resource: json.RawMessage(`{}`),
		Grant: json.RawMessage(`{}`), GrantLimits: json.RawMessage(`{}`),
		IdempotencyKey: "idem-conflict",
	})
	var api *wallet.APIError
	if !errors.As(err, &api) || api.Status != http.StatusConflict || api.ErrorCode != wallet.CodeIdempotencyKeyConflicts {
		t.Fatalf("got %v", err)
	}
}

func TestCreateResourceControlAssertionRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.CreateResourceControlAssertion(context.Background(), wallet.CreateResourceControlAssertionInput{
		ChallengeToken: "chal",
	})
	if !errors.Is(err, wallet.ErrMissingIdempotencyKey) {
		t.Fatalf("got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("HTTP must not run")
	}
}

func assertAllowedHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	allowed := map[string]struct{}{
		"Accept": {}, "Content-Type": {}, "X-Api-Key": {}, "Idempotency-Key": {},
		// httptest / Go may set these transport headers; ignore them.
		"User-Agent": {}, "Content-Length": {}, "Accept-Encoding": {},
	}
	for name := range r.Header {
		canon := http.CanonicalHeaderKey(name)
		if _, ok := allowed[canon]; ok {
			continue
		}
		// Explicitly forbid Auth Controller / Runtime envelopes.
		lower := strings.ToLower(name)
		if strings.Contains(lower, "controller") || strings.Contains(lower, "runtime") ||
			strings.HasPrefix(lower, "x-agentauth") || strings.Contains(lower, "signature") {
			t.Fatalf("forbidden header %q", name)
		}
		t.Fatalf("unexpected header %q", name)
	}
}

func TestCanonicalPaymentAndPermit2Keys(t *testing.T) {
	t.Parallel()
	asset := "0x75edC9335175Fc0552D51D48439F229c10420fe3"
	ready := wallet.CanonicalPaymentReadyKey("wlt_1", 968, asset)
	if ready != "payment-ready:wlt_1:968:"+strings.ToLower(asset) {
		t.Fatalf("ready key = %q", ready)
	}
	setup := wallet.CanonicalPermit2SetupKey("wlt_1", 968, asset)
	if setup != "permit2-setup:wlt_1:968:"+strings.ToLower(asset) {
		t.Fatalf("setup key = %q", setup)
	}
}

func TestEnsurePaymentReadinessReadyAndSetupInProgress(t *testing.T) {
	t.Parallel()
	const (
		walletID = "wlt_1"
		asset    = "0x75edC9335175Fc0552D51D48439F229c10420fe3"
		receiver = "0x1111111111111111111111111111111111111111"
	)
	wantKey := wallet.CanonicalPaymentReadyKey(walletID, 968, asset)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/wallets/wlt_1/payment-readiness" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "test-key" {
			t.Fatalf("missing API key")
		}
		if r.Header.Get("Idempotency-Key") != wantKey {
			t.Fatalf("idempotency=%q want %q", r.Header.Get("Idempotency-Key"), wantKey)
		}
		assertAllowedHeaders(t, r)
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if len(req) != 3 {
			t.Fatalf("body must be chain_id/asset/receiver only: %s", body)
		}
		if int64(req["chain_id"].(float64)) != 968 || req["asset"] != asset || req["receiver"] != receiver {
			t.Fatalf("bad body: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "SETUP_IN_PROGRESS", "user_op_hash": "0xapprove1",
			})
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "READY"})
	}))
	t.Cleanup(srv.Close)

	c, err := wallet.New(testConfig(srv.URL, "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	in := wallet.PaymentReadinessInput{
		WalletID: walletID, ChainID: 968, Asset: asset, Receiver: receiver,
		IdempotencyKey: wantKey,
	}
	first, err := c.EnsurePaymentReadiness(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != wallet.PaymentReadinessStatusSetupInProgress || first.UserOpHash != "0xapprove1" {
		t.Fatalf("setup: %+v", first)
	}
	second, err := c.EnsurePaymentReadiness(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != wallet.PaymentReadinessStatusReady || second.UserOpHash != "" {
		t.Fatalf("ready: %+v", second)
	}
}

func TestEnsurePaymentReadinessRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.EnsurePaymentReadiness(context.Background(), wallet.PaymentReadinessInput{
		WalletID: "wlt_1", ChainID: 968, Asset: "0xabc", Receiver: "0xdef",
	})
	if !errors.Is(err, wallet.ErrMissingIdempotencyKey) {
		t.Fatalf("got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("HTTP must not run")
	}
}

func TestEnsurePaymentReadinessFundRequired(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error_code": wallet.CodeFundRequired, "error_message": "need USDT or BOT",
		})
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.EnsurePaymentReadiness(context.Background(), wallet.PaymentReadinessInput{
		WalletID: "wlt_1", ChainID: 968,
		Asset:          "0x75edC9335175Fc0552D51D48439F229c10420fe3",
		Receiver:       "0x1111111111111111111111111111111111111111",
		IdempotencyKey: wallet.CanonicalPaymentReadyKey("wlt_1", 968, "0x75edC9335175Fc0552D51D48439F229c10420fe3"),
	})
	if !wallet.IsFundRequired(err) || wallet.IsRetryable(err) {
		t.Fatalf("got %v", err)
	}
}

func TestCreatePermit2ApprovalSuccessAndReplay(t *testing.T) {
	t.Parallel()
	const (
		walletID = "wlt_1"
		asset    = "0x75edC9335175Fc0552D51D48439F229c10420fe3"
		project  = "prj_1"
	)
	wantKey := wallet.CanonicalPermit2SetupKey(walletID, 968, asset)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/wallets/wlt_1/payment-setup/permit2-approval" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Idempotency-Key") != wantKey {
			t.Fatalf("idempotency=%q", r.Header.Get("Idempotency-Key"))
		}
		assertAllowedHeaders(t, r)
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		for _, forbidden := range []string{"target", "spender", "amount", "calldata", "paymaster"} {
			if _, ok := req[forbidden]; ok {
				t.Fatalf("must not send %s: %s", forbidden, body)
			}
		}
		if req["payer_project_id"] != project || req["approval_policy"] != wallet.Permit2ApprovalPolicy {
			t.Fatalf("bad body: %s", body)
		}
		if req["approval_id"] != wantKey {
			t.Fatalf("approval_id=%v", req["approval_id"])
		}
		n := hits.Add(1)
		status := http.StatusAccepted
		replayed := false
		if n > 1 {
			status = http.StatusOK
			replayed = true
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_operation": map[string]any{
				"user_op_hash": "0xpermit2", "wallet_id": walletID, "chain_id": 968,
				"op_type": "PERMIT2_APPROVE", "status": "SUBMITTED", "sender": "0x2",
				"attempt": 1, "created_at": "2026-03-15T00:00:00Z", "updated_at": "2026-03-15T00:00:00Z",
			},
			"replayed": replayed,
		})
	}))
	t.Cleanup(srv.Close)

	c, err := wallet.New(testConfig(srv.URL, "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	in := wallet.CreatePermit2ApprovalInput{
		WalletID: walletID, PayerProjectID: project, ChainID: 968, Asset: asset,
		ApprovalID: wantKey, IdempotencyKey: wantKey,
	}
	first, err := c.CreatePermit2Approval(context.Background(), in)
	if err != nil || first.Replayed || first.UserOperation.UserOpHash != "0xpermit2" {
		t.Fatalf("first: %+v err=%v", first, err)
	}
	second, err := c.CreatePermit2Approval(context.Background(), in)
	if err != nil || !second.Replayed || second.UserOperation.UserOpHash != "0xpermit2" {
		t.Fatalf("replay: %+v err=%v", second, err)
	}
}

func TestCreatePermit2ApprovalRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	_, err := c.CreatePermit2Approval(context.Background(), wallet.CreatePermit2ApprovalInput{
		WalletID: "wlt_1", PayerProjectID: "prj", ChainID: 968,
		Asset: "0xabc", ApprovalID: "id",
	})
	if !errors.Is(err, wallet.ErrMissingIdempotencyKey) {
		t.Fatalf("got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("HTTP must not run")
	}
}

func TestCreatePermit2ApprovalLegacyForbidden(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error_code": wallet.CodeLegacyPaymentForbidden, "error_message": "protected",
		})
	}))
	t.Cleanup(srv.Close)

	c, _ := wallet.New(testConfig(srv.URL, "k"))
	asset := "0x75edC9335175Fc0552D51D48439F229c10420fe3"
	key := wallet.CanonicalPermit2SetupKey("wlt_1", 968, asset)
	_, err := c.CreatePermit2Approval(context.Background(), wallet.CreatePermit2ApprovalInput{
		WalletID: "wlt_1", PayerProjectID: "prj", ChainID: 968, Asset: asset,
		ApprovalID: key, IdempotencyKey: key,
	})
	if !wallet.IsLegacyPaymentForbidden(err) || wallet.IsRetryable(err) {
		t.Fatalf("got %v", err)
	}
}
