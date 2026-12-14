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
