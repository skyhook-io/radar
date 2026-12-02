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
		profile string
		wantErr bool
	}{
		{name: "unset is legacy", env: nil, want: ImpersonationConfig{Mode: ImpersonationLegacy}},
		{name: "legacy ignores profile and tiers", env: map[string]string{ImpersonationModeEnv: "legacy", ImpersonationProfileEnv: "operate", ImpersonationTiersEnv: "shell"}, want: ImpersonationConfig{Mode: ImpersonationLegacy}},
		{name: "constrained without tiers", env: map[string]string{ImpersonationModeEnv: "constrained", ImpersonationProfileEnv: "read"}, want: ImpersonationConfig{Mode: ImpersonationConstrained, Profile: "read", Tiers: []string{}}, profile: "read"},
		{name: "constrained with tiers", env: map[string]string{ImpersonationModeEnv: " Constrained ", ImpersonationProfileEnv: "operate", ImpersonationTiersEnv: "shell, gitops,,future-tier"}, want: ImpersonationConfig{Mode: ImpersonationConstrained, Profile: "operate", Tiers: []string{"shell", "gitops", "future-tier"}}, profile: "operate+shell,gitops,future-tier"},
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
			if p := got.TunnelProfile(); p != tt.profile {
				t.Fatalf("TunnelProfile = %q, want %q", p, tt.profile)
			}
		})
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
	SetImpersonationConfig(ImpersonationConfig{Mode: ImpersonationConstrained, Profile: "read"})
	if !ConstrainedImpersonation() {
		t.Fatal("constrained mode not reported")
	}
	SetCredentialMode(CredentialsUserToken)
	if ConstrainedImpersonation() {
		t.Fatal("user-token mode never impersonates")
	}
}
