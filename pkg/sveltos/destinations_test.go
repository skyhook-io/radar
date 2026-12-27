package sveltos

import "testing"

func TestRegistrationSourceRejectsForeignCluster(t *testing.T) {
	foreign := targetingObject(t, "postgresql.cnpg.io", "Cluster", "fleet/data", "{}")
	if RegistrationSource(nil) != (ConnectionSource{}) || RegistrationSource(foreign) != (ConnectionSource{}) {
		t.Fatal("unrelated object supplied a connection")
	}
}
