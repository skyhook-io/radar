package resourceactions

import "testing"

func TestActionKeyValidAndID(t *testing.T) {
	tests := []struct {
		name      string
		key       ActionKey
		wantValid bool
		wantID    ActionID
	}{
		{
			name:      "core group maps to core prefix",
			key:       ActionKey{Group: "", Kind: "Pod", Verb: "exec"},
			wantValid: true,
			wantID:    "core/Pod/exec",
		},
		{
			name:      "named group preserved",
			key:       ActionKey{Group: "apps", Kind: "Deployment", Verb: "scale"},
			wantValid: true,
			wantID:    "apps/Deployment/scale",
		},
		{
			name:      "crd group disambiguates kind",
			key:       ActionKey{Group: "postgresql.cnpg.io", Kind: "Cluster", Verb: "restart"},
			wantValid: true,
			wantID:    "postgresql.cnpg.io/Cluster/restart",
		},
		{
			name:      "missing kind is invalid",
			key:       ActionKey{Group: "apps", Verb: "scale"},
			wantValid: false,
		},
		{
			name:      "missing verb is invalid",
			key:       ActionKey{Group: "apps", Kind: "Deployment"},
			wantValid: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.key.Valid(); got != tc.wantValid {
				t.Fatalf("ActionKey.Valid() = %v, want %v", got, tc.wantValid)
			}
			if tc.wantValid {
				if got := tc.key.ID(); got != tc.wantID {
					t.Fatalf("ActionKey.ID() = %q, want %q", got, tc.wantID)
				}
			}
		})
	}
}
