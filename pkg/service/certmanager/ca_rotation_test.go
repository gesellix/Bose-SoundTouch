package certmanager

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceCA(t *testing.T) {
	cm, _ := newTestManager(t)
	oldLeaf := ensure(t, cm, true)
	oldCA := cm.CACert()

	next, err := cm.PrepareNextCA()
	if err != nil {
		t.Fatal(err)
	}

	// Speakers may already have it, so a second attempt must not create another.
	again, err := cm.PrepareNextCA()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(next, again) {
		t.Error("PrepareNextCA created a second CA")
	}

	if !cm.CACert().Equal(oldCA) || !cm.ServingCertificate().Equal(oldLeaf) {
		t.Error("preparing the new CA changed what is in use")
	}

	nextCert := cm.NextCACert()

	if err := cm.ActivateNextCA(); err != nil {
		t.Fatal(err)
	}

	if !cm.CACert().Equal(nextCert) {
		t.Error("the prepared CA isn't the current one")
	}

	if err := cm.ServingCertificate().CheckSignatureFrom(nextCert); err != nil {
		t.Errorf("the served certificate isn't signed by the new CA: %v", err)
	}

	if cm.NextCACert() != nil {
		t.Error("the new CA is still marked as prepared")
	}

	if previous, _ := cm.PreviousCACert(); previous == nil || !previous.Equal(oldCA) {
		t.Error("the previous CA isn't kept for the cleanup")
	}

	if err := cm.ForgetPreviousCA(); err != nil {
		t.Fatal(err)
	}

	if previous, _ := cm.PreviousCACert(); previous != nil {
		t.Error("the previous CA is still there")
	}

	ensure(t, cm, false)
}

func TestFailedSwitchKeepsTheCurrentCA(t *testing.T) {
	cm, _ := newTestManager(t)
	oldLeaf := ensure(t, cm, true)
	oldCA := cm.CACert()

	if _, err := cm.PrepareNextCA(); err != nil {
		t.Fatal(err)
	}

	// Makes writing the new server certificate fail, after the CA was switched.
	if err := os.MkdirAll(filepath.Join(cm.GetServerCertPEMPath()+".tmp", "x"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := cm.ActivateNextCA(); err == nil {
		t.Fatal("expected an error")
	}

	if !cm.CACert().Equal(oldCA) || !cm.ServingCertificate().Equal(oldLeaf) {
		t.Error("the old CA and server certificate aren't in use anymore")
	}

	if previous, _ := cm.PreviousCACert(); previous != nil {
		t.Error("a cleanup is pending although nothing was replaced")
	}

	if cm.NextCACert() == nil {
		t.Error("the prepared CA is gone, speakers may already have it")
	}
}
