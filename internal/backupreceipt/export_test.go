package backupreceipt

import "github.com/Hikyo-Org/hikyo/internal/releaseidentity"

func (c *Ciphertext) Digest() releaseidentity.Digest {
	if c == nil {
		return ""
	}
	return c.digest
}

func (c *Ciphertext) Size() int64 {
	if c == nil {
		return 0
	}
	return c.size
}

func (t KeyTransition) NextOperator() PinnedOperator { return t.next }

func (a *AuthenticatedArchive) ReceiptDigest() releaseidentity.Digest {
	if !a.Valid() {
		return ""
	}
	return a.receiptDigest
}
