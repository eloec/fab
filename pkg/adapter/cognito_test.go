package adapter_test

import (
	"context"
	"testing"

	"github.com/fab-oss/foundry/pkg/adapter"
)

func TestCognitoIssueAndVerify(t *testing.T) {
	a, err := adapter.Default().Build(adapter.FacadeAuth, "cognito", adapter.Config{
		"signer_key":   "demo-secret",
		"region":       "us-east-1",
		"user_pool_id": "us-east-1_AbCDeFgHi",
	})
	if err != nil {
		t.Fatalf("build cognito: %v", err)
	}
	auth, ok := a.(adapter.AuthFacade)
	if !ok {
		t.Fatalf("cognito did not satisfy AuthFacade")
	}
	tok, err := auth.IssueToken(context.Background(), "u_42", 60)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	id, err := auth.VerifyToken(context.Background(), tok)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if id.UserID != "u_42" || id.Provider != "cognito" {
		t.Errorf("identity: %+v", id)
	}
}

func TestCognitoRejectsTamperedSignature(t *testing.T) {
	a, _ := adapter.Default().Build(adapter.FacadeAuth, "cognito", adapter.Config{"signer_key": "k"})
	auth := a.(adapter.AuthFacade)
	tok, _ := auth.IssueToken(context.Background(), "u_1", 60)
	tampered := tok[:len(tok)-2] + "AA"
	if _, err := auth.VerifyToken(context.Background(), tampered); err == nil {
		t.Errorf("tampered token should fail verification")
	}
}
