package auth

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestValidateJWT(t *testing.T) {
	userID := uuid.New()
	secret := "super-secret-key"

	// 1. Test creating and validating a valid token
	validToken, err := MakeJWT(userID, secret, time.Hour)
	if err != nil {
		t.Fatalf("failed to create valid token: %v", err)
	}

	gotUserID, err := ValidateJWT(validToken, secret)
	if err != nil {
		t.Fatalf("expected valid token to pass, got error: %v", err)
	}
	if gotUserID != userID {
		t.Errorf("expected userID %v, got %v", userID, gotUserID)
	}

	// 2. Test that expired tokens are rejected
	expiredToken, err := MakeJWT(userID, secret, -time.Hour)
	if err != nil {
		t.Fatalf("failed to create expired token: %v", err)
	}

	_, err = ValidateJWT(expiredToken, secret)
	if err == nil {
		t.Errorf("expected expired token to be rejected, but got no error")
	}

	// 3. Test that tokens signed with the wrong secret are rejected
	_, err = ValidateJWT(validToken, "wrong-secret-key")
	if err == nil {
		t.Errorf("expected token with wrong secret to be rejected, but got no error")
	}
}
