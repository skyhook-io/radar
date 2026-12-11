package auth

import (
	"reflect"
	"testing"
)

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestImpersonationConfigFromEnv(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    ImpersonationConfig
		wantErr bool
	}{
		{name: "unset is legacy", env: nil, want: ImpersonationConfig{Mode: ImpersonationLegacy}},
		{name: "legacy", env: map[string]string{ImpersonationModeEnv: "legacy"}, want: ImpersonationConfig{Mode: ImpersonationLegacy}},
		{name: "constrained", env: map[string]string{ImpersonationModeEnv: " Constrained "}, want: ImpersonationConfig{Mode: ImpersonationConstrained}},
		{name: "older chart's profile and tiers are ignored", env: map[string]string{ImpersonationModeEnv: "constrained", "RADAR_IMPERSONATION_PROFILE": "operate", "RADAR_IMPERSONATION_TIERS": "shell"}, want: ImpersonationConfig{Mode: ImpersonationConstrained}},
		{name: "unknown mode fails", env: map[string]string{ImpersonationModeEnv: "constraind"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ImpersonationConfigFromEnv(envFrom(tt.env))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCeilingNeedString(t *testing.T) {
	for _, tc := range []struct {
		need CeilingNeed
		want string
	}{
		{CeilingNeed{Capabilities: []string{"operate"}, Namespace: "shop"}, "operate in shop"},
		{CeilingNeed{Capabilities: []string{"edit", "secrets"}, Namespace: "staging"}, "edit and secrets in staging"},
		{CeilingNeed{Capabilities: []string{"nodes"}}, "nodes"},
	} {
		if got := tc.need.String(); got != tc.want {
			t.Errorf("String() = %q, want %q", got, tc.want)
		}
	}
}

func TestConstrainedImpersonationNeverInUserTokenMode(t *testing.T) {
	t.Cleanup(func() {
		SetImpersonationConfig(ImpersonationConfig{Mode: ImpersonationLegacy})
		SetCredentialMode(CredentialsImpersonate)
	})
	if ConstrainedImpersonation() {
		t.Fatal("default must be legacy")
	}
	SetImpersonationConfig(ImpersonationConfig{Mode: ImpersonationConstrained})
	if !ConstrainedImpersonation() {
		t.Fatal("constrained mode not reported")
	}
	SetCredentialMode(CredentialsUserToken)
	if ConstrainedImpersonation() {
		t.Fatal("user-token mode never impersonates")
	}
}
