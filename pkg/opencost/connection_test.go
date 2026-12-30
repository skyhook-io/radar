package opencost

import (
	"errors"
	"strings"
	"testing"
)

func TestConnectionValidateRequiresURLWithAPIKey(t *testing.T) {
	if err := (Connection{APIKey: "kubecost-secret-key"}).Validate(); !errors.Is(err, ErrAPIKeyRequiresURL) {
		t.Fatalf("API key without URL = %v, want ErrAPIKeyRequiresURL", err)
	} else if strings.Contains(err.Error(), "kubecost-secret-key") {
		t.Fatalf("error echoed API key: %v", err)
	}
	if err := (Connection{URL: "   ", APIKey: "kubecost-secret-key"}).Validate(); !errors.Is(err, ErrAPIKeyRequiresURL) {
		t.Fatalf("whitespace URL with API key = %v, want ErrAPIKeyRequiresURL", err)
	}
	if err := (Connection{}).Validate(); err != nil {
		t.Fatalf("credential-free discovery should validate: %v", err)
	}
	if err := (Connection{URL: "https://kubecost.example.com/model", APIKey: "kubecost-secret-key"}).Validate(); err != nil {
		t.Fatalf("explicit URL with API key should validate: %v", err)
	}
}
