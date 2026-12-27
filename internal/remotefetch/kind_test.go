package remotefetch

import "testing"

func TestCredentialKind(t *testing.T) {
	v2, err := EncodePairedCredentialV2("token", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	for credential, want := range map[string]string{
		"hik_1_ic_pasted":        KindStatic,
		"hikyo-paired-v1:sample": KindPairingV1,
		v2:                       KindPairingV2,
		"hikyo-paired-v9:sample": KindUnknown,
	} {
		if got := CredentialKind(credential); got != want {
			t.Errorf("CredentialKind(%.20q) = %q, want %q", credential, got, want)
		}
	}
}
