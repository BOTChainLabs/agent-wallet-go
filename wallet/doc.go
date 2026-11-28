// Package wallet is the BOT Chain server-side wallet SDK.
//
// It calls Wallet Service over HTTP with a project API Key. It does not hold
// Owner private keys and does not build UserOperations.
//
// Contract: wallet-service docs/openapi/wallet-external.v1.yaml (info.version 0.1.0).
// Method surface and error classification align with @botchainlabs/agent-wallet (TS).
package wallet
