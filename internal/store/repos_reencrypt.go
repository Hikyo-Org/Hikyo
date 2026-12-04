package store

import (
	"context"
	"database/sql"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
	"github.com/jackc/pgx/v5/pgtype"
)

// ReencryptRepo is the instance-credential reencrypt surface (#75/#187): the
// instance-DEK ciphertext columns the `reencrypt --instance` walk moves onto the
// active version. They live on one repo rather than spread across auth, factors,
// providers, saml, remotes and PKI issuers because they share one operation (OpReencryptInstance)
// and one walk shape. class=authn/instance: no tenant chain.
//
// Versioned tables carry dek_version + row_version, so their re-seal is a
// compare-and-swap on row_version (the anti-resurrection guard) that also stamps
// the new dek_version. remotes has neither, so its re-seal CASes on the old blob.
// Temporary self-config inputs also guard the old blob against delete/reinsert.
type ReencryptRepo interface {
	ListPairingInvitesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptPairingInvites(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error)

	ListPairingExchangesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptPairingExchanges(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error)
	ListPairedConnectionsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptPairedConnections(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error)

	ListSelfConfigSeedInputsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptSelfConfigSeedInput(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte, dekVersion, rowVersion uint32) (bool, error)
	ListPasswordCredsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptPasswordCred(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error)
	ListTotpCredsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptTotpCred(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error)
	ListRecoveryCodesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptRecoveryCodes(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error)
	ListOidcProvidersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptOidcProvider(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error)
	ListOauth2ProvidersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptOauth2Provider(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error)
	ListSamlKeysForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptSamlKey(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error)
	ListOidcLifecycleSecretsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptOidcLifecycleSecret(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error)
	ListRemotesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptRemote(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error)
	ListPkiIssuersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error)
	ReencryptPkiIssuer(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error)
}

// ReencryptInstanceRow is one instance credential row the walk considers: its id
// (the AAD owner_row and CAS key), the sealed ciphertext, and, for versioned
// tables, the DEK version it is on and the row version to CAS against.
// DEKVersion is zero for remotes and must not be interpreted; that table's
// registry binding reads the authenticated ciphertext-header version instead.
type ReencryptInstanceRow struct {
	ID         string
	Ciphertext []byte
	DEKVersion uint32
	RowVersion uint32
}

type sqliteReencrypt struct {
	q   *sqlitegen.Queries
	tok *authz.TxToken
}

func (r sqliteRepos) Reencrypt() ReencryptRepo {
	return sqliteReencrypt{q: sqlitegen.New(r.db), tok: r.tok}
}

type pgReencrypt struct {
	q   *pggen.Queries
	tok *authz.TxToken
}

func (r pgRepos) Reencrypt() ReencryptRepo {
	return pgReencrypt{q: pggen.New(r.db), tok: r.tok}
}

// --- sqlite ---

func (r sqliteReencrypt) ListPasswordCredsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPasswordCreds, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListPasswordCredsForReencrypt(ctx, sqlitegen.ListPasswordCredsForReencryptParams{AccountID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.AccountID, x.Verifier, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptPasswordCred(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPasswordCred, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPasswordCred(ctx, sqlitegen.ReencryptPasswordCredParams{Ct: newCiphertext, DekVersion: int64(dekVersion), AccountID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r sqliteReencrypt) ListTotpCredsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListTotpCreds, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListTotpCredsForReencrypt(ctx, sqlitegen.ListTotpCredsForReencryptParams{ID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.Seed, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptTotpCred(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptTotpCred, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptTotpCred(ctx, sqlitegen.ReencryptTotpCredParams{Ct: newCiphertext, DekVersion: int64(dekVersion), ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r sqliteReencrypt) ListRecoveryCodesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListRecoveryCodes, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListRecoveryCodesForReencrypt(ctx, sqlitegen.ListRecoveryCodesForReencryptParams{AccountID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.AccountID, x.Batch, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptRecoveryCodes(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptRecoveryCodes, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptRecoveryCodes(ctx, sqlitegen.ReencryptRecoveryCodesParams{Ct: newCiphertext, DekVersion: int64(dekVersion), AccountID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r sqliteReencrypt) ListOidcProvidersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListOidcProviders, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListOidcProvidersForReencrypt(ctx, sqlitegen.ListOidcProvidersForReencryptParams{ID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.ClientSecret, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptOidcProvider(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptOidcProvider, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptOidcProvider(ctx, sqlitegen.ReencryptOidcProviderParams{Ct: newCiphertext, DekVersion: int64(dekVersion), ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

// ListOauth2ProvidersForReencrypt pages through SQLite provider ciphertexts.
func (r sqliteReencrypt) ListOauth2ProvidersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListOauth2Providers, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListOauth2ProvidersForReencrypt(ctx, sqlitegen.ListOauth2ProvidersForReencryptParams{ID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.ClientSecret, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ReencryptOauth2Provider replaces SQLite ciphertext when its version matches.
func (r sqliteReencrypt) ReencryptOauth2Provider(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptOauth2Provider, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptOauth2Provider(ctx, sqlitegen.ReencryptOauth2ProviderParams{Ct: newCiphertext, DekVersion: int64(dekVersion), ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r sqliteReencrypt) ListSamlKeysForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListSamlKeys, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListSamlKeysForReencrypt(ctx, sqlitegen.ListSamlKeysForReencryptParams{ID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.EncryptedPrivateKey, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptSamlKey(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptSamlKey, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptSamlKey(ctx, sqlitegen.ReencryptSamlKeyParams{Ct: newCiphertext, DekVersion: int64(dekVersion), ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r sqliteReencrypt) ListOidcLifecycleSecretsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListOidcLifecycleSecrets, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListOidcLifecycleSecretsForReencrypt(ctx, sqlitegen.ListOidcLifecycleSecretsForReencryptParams{ID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		out = append(out, ReencryptInstanceRow{ID: x.ID, Ciphertext: x.LifecycleSecret})
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptOidcLifecycleSecret(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptOidcLifecycleSecret, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptOidcLifecycleSecret(ctx, sqlitegen.ReencryptOidcLifecycleSecretParams{NewCt: newCiphertext, ID: id, OldCt: oldCiphertext})
	return n == 1, err
}

func (r sqliteReencrypt) ListRemotesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListRemotes, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListRemotesForReencrypt(ctx, sqlitegen.ListRemotesForReencryptParams{ID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		out = append(out, ReencryptInstanceRow{ID: x.ID, Ciphertext: x.CredentialSealed})
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptRemote(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptRemote, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptRemote(ctx, sqlitegen.ReencryptRemoteParams{NewCt: newCiphertext, ID: id, OldCt: oldCiphertext})
	return n == 1, err
}

// --- postgres ---

func (r pgReencrypt) ListPasswordCredsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPasswordCreds, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListPasswordCredsForReencrypt(ctx, pggen.ListPasswordCredsForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.AccountID, x.Verifier, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r pgReencrypt) ReencryptPasswordCred(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPasswordCred, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPasswordCred(ctx, pggen.ReencryptPasswordCredParams{Ct: newCiphertext, DekVersion: int64(dekVersion), AccountID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r pgReencrypt) ListTotpCredsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListTotpCreds, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListTotpCredsForReencrypt(ctx, pggen.ListTotpCredsForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.Seed, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r pgReencrypt) ReencryptTotpCred(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptTotpCred, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptTotpCred(ctx, pggen.ReencryptTotpCredParams{Ct: newCiphertext, DekVersion: int64(dekVersion), ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r pgReencrypt) ListRecoveryCodesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListRecoveryCodes, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListRecoveryCodesForReencrypt(ctx, pggen.ListRecoveryCodesForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.AccountID, x.Batch, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r pgReencrypt) ReencryptRecoveryCodes(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptRecoveryCodes, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptRecoveryCodes(ctx, pggen.ReencryptRecoveryCodesParams{Ct: newCiphertext, DekVersion: int64(dekVersion), AccountID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r pgReencrypt) ListOidcProvidersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListOidcProviders, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListOidcProvidersForReencrypt(ctx, pggen.ListOidcProvidersForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.ClientSecret, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r pgReencrypt) ReencryptOidcProvider(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptOidcProvider, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptOidcProvider(ctx, pggen.ReencryptOidcProviderParams{Ct: newCiphertext, DekVersion: int64(dekVersion), ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

// ListOauth2ProvidersForReencrypt pages through PostgreSQL provider ciphertexts.
func (r pgReencrypt) ListOauth2ProvidersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListOauth2Providers, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListOauth2ProvidersForReencrypt(ctx, pggen.ListOauth2ProvidersForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.ClientSecret, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// ReencryptOauth2Provider replaces PostgreSQL ciphertext when its version matches.
func (r pgReencrypt) ReencryptOauth2Provider(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptOauth2Provider, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptOauth2Provider(ctx, pggen.ReencryptOauth2ProviderParams{Ct: newCiphertext, DekVersion: int64(dekVersion), ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r pgReencrypt) ListSamlKeysForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListSamlKeys, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListSamlKeysForReencrypt(ctx, pggen.ListSamlKeysForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.EncryptedPrivateKey, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r pgReencrypt) ReencryptSamlKey(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptSamlKey, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptSamlKey(ctx, pggen.ReencryptSamlKeyParams{Ct: newCiphertext, DekVersion: int64(dekVersion), ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r pgReencrypt) ListOidcLifecycleSecretsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListOidcLifecycleSecrets, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListOidcLifecycleSecretsForReencrypt(ctx, pggen.ListOidcLifecycleSecretsForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		out = append(out, ReencryptInstanceRow{ID: x.ID, Ciphertext: x.LifecycleSecret})
	}
	return out, nil
}

func (r pgReencrypt) ReencryptOidcLifecycleSecret(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptOidcLifecycleSecret, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptOidcLifecycleSecret(ctx, pggen.ReencryptOidcLifecycleSecretParams{NewCt: newCiphertext, ID: id, OldCt: oldCiphertext})
	return n == 1, err
}

func (r pgReencrypt) ListRemotesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListRemotes, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListRemotesForReencrypt(ctx, pggen.ListRemotesForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		out = append(out, ReencryptInstanceRow{ID: x.ID, Ciphertext: x.CredentialSealed})
	}
	return out, nil
}

func (r pgReencrypt) ReencryptRemote(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptRemote, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptRemote(ctx, pggen.ReencryptRemoteParams{NewCt: newCiphertext, ID: id, OldCt: oldCiphertext})
	return n == 1, err
}

func (r sqliteReencrypt) ListSelfConfigSeedInputsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListSelfConfigSeedInputs, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListSelfConfigSeedInputsForReencrypt(ctx, sqlitegen.ListSelfConfigSeedInputsForReencryptParams{Cursor: cursor, PageLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.NodeID, x.Ciphertext, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptSelfConfigSeedInput(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptSelfConfigSeedInput, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptSelfConfigSeedInput(ctx, sqlitegen.ReencryptSelfConfigSeedInputParams{Ct: newCiphertext, OldCt: oldCiphertext, DekVersion: int64(dekVersion), NodeID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r pgReencrypt) ListSelfConfigSeedInputsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListSelfConfigSeedInputs, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListSelfConfigSeedInputsForReencrypt(ctx, pggen.ListSelfConfigSeedInputsForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.NodeID, x.Ciphertext, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r pgReencrypt) ReencryptSelfConfigSeedInput(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptSelfConfigSeedInput, r.tok); err != nil {
		return false, err
	}
	checkedDekVersion, err := checkedPGInt32(int64(dekVersion))
	if err != nil {
		return false, err
	}

	checkedRowVersion, err := checkedPGInt32(int64(rowVersion))
	if err != nil {
		return false, err
	}

	n, err := r.q.ReencryptSelfConfigSeedInput(ctx, pggen.ReencryptSelfConfigSeedInputParams{Ct: newCiphertext, OldCt: oldCiphertext, DekVersion: checkedDekVersion, NodeID: id, RowVersion: checkedRowVersion})
	return n == 1, err
}

func (r sqliteReencrypt) ListPkiIssuersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPkiIssuers, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListPkiIssuersForReencrypt(ctx, sqlitegen.ListPkiIssuersForReencryptParams{ID: cursor, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.EncryptedPrivateKey, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r sqliteReencrypt) ReencryptPkiIssuer(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPkiIssuer, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPkiIssuer(ctx, sqlitegen.ReencryptPkiIssuerParams{Ct: newCiphertext, DekVersion: sql.NullInt64{Int64: int64(dekVersion), Valid: true}, ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func (r pgReencrypt) ListPkiIssuersForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPkiIssuers, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}

	rows, err := r.q.ListPkiIssuersForReencrypt(ctx, pggen.ListPkiIssuersForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, x := range rows {
		item, err := storedReencryptInstanceRow(x.ID, x.EncryptedPrivateKey, int64(x.DekVersion), int64(x.RowVersion))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (r pgReencrypt) ReencryptPkiIssuer(ctx context.Context, p authz.Proof, id string, newCiphertext []byte, dekVersion, rowVersion uint32) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPkiIssuer, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPkiIssuer(ctx, pggen.ReencryptPkiIssuerParams{Ct: newCiphertext, DekVersion: pgtype.Int8{Int64: int64(dekVersion), Valid: true}, ID: id, RowVersion: int64(rowVersion)})
	return n == 1, err
}

func storedReencryptInstanceRow(id string, ciphertext []byte, dekVersion, rowVersion int64) (ReencryptInstanceRow, error) {
	dek, err := checkedStoredDEKVersion(dekVersion)
	if err != nil {
		return ReencryptInstanceRow{}, err
	}
	row, err := checkedStoredUint32("row_version", rowVersion)
	if err != nil {
		return ReencryptInstanceRow{}, err
	}
	return ReencryptInstanceRow{ID: id, Ciphertext: ciphertext, DEKVersion: dek, RowVersion: row}, nil
}

func (r sqliteReencrypt) ListPairingInvitesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPairingInvites, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListPairingInvitesForReencrypt(ctx, sqlitegen.ListPairingInvitesForReencryptParams{Cursor: cursor, PageLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, ReencryptInstanceRow{ID: row.ID, Ciphertext: row.PakeSealed})
	}
	return out, nil
}
func (r sqliteReencrypt) ReencryptPairingInvites(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPairingInvites, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPairingInvites(ctx, sqlitegen.ReencryptPairingInvitesParams{NewCt: newCiphertext, OldCt: oldCiphertext, ID: id})
	return n == 1, err
}

func (r pgReencrypt) ListPairingInvitesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPairingInvites, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListPairingInvitesForReencrypt(ctx, pggen.ListPairingInvitesForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, ReencryptInstanceRow{ID: row.ID, Ciphertext: row.PakeSealed})
	}
	return out, nil
}
func (r pgReencrypt) ReencryptPairingInvites(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPairingInvites, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPairingInvites(ctx, pggen.ReencryptPairingInvitesParams{NewCt: newCiphertext, OldCt: oldCiphertext, ID: id})
	return n == 1, err
}

func (r sqliteReencrypt) ListPairingExchangesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPairingExchanges, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListPairingExchangesForReencrypt(ctx, sqlitegen.ListPairingExchangesForReencryptParams{Cursor: cursor, PageLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, ReencryptInstanceRow{ID: row.ID, Ciphertext: row.StateSealed})
	}
	return out, nil
}
func (r sqliteReencrypt) ReencryptPairingExchanges(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPairingExchanges, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPairingExchanges(ctx, sqlitegen.ReencryptPairingExchangesParams{NewCt: newCiphertext, OldCt: oldCiphertext, ID: id})
	return n == 1, err
}
func (r sqliteReencrypt) ListPairedConnectionsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPairedConnections, r.tok); err != nil {
		return nil, err
	}
	rows, err := r.q.ListPairedConnectionsForReencrypt(ctx, sqlitegen.ListPairedConnectionsForReencryptParams{Cursor: cursor, PageLimit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, ReencryptInstanceRow{ID: row.ConnectionID, Ciphertext: row.PopKeySealed})
	}
	return out, nil
}
func (r sqliteReencrypt) ReencryptPairedConnections(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPairedConnections, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPairedConnections(ctx, sqlitegen.ReencryptPairedConnectionsParams{NewCt: newCiphertext, OldCt: oldCiphertext, ID: id})
	return n == 1, err
}

func (r pgReencrypt) ListPairingExchangesForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPairingExchanges, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListPairingExchangesForReencrypt(ctx, pggen.ListPairingExchangesForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, ReencryptInstanceRow{ID: row.ID, Ciphertext: row.StateSealed})
	}
	return out, nil
}
func (r pgReencrypt) ReencryptPairingExchanges(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPairingExchanges, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPairingExchanges(ctx, pggen.ReencryptPairingExchangesParams{NewCt: newCiphertext, OldCt: oldCiphertext, ID: id})
	return n == 1, err
}
func (r pgReencrypt) ListPairedConnectionsForReencrypt(ctx context.Context, p authz.Proof, cursor string, limit int) ([]ReencryptInstanceRow, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptListPairedConnections, r.tok); err != nil {
		return nil, err
	}
	checkedLimit, err := checkedPGInt32(int64(limit))
	if err != nil {
		return nil, err
	}
	rows, err := r.q.ListPairedConnectionsForReencrypt(ctx, pggen.ListPairedConnectionsForReencryptParams{Cursor: cursor, PageLimit: checkedLimit})
	if err != nil {
		return nil, err
	}
	out := make([]ReencryptInstanceRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, ReencryptInstanceRow{ID: row.ConnectionID, Ciphertext: row.PopKeySealed})
	}
	return out, nil
}
func (r pgReencrypt) ReencryptPairedConnections(ctx context.Context, p authz.Proof, id string, newCiphertext, oldCiphertext []byte) (bool, error) {
	if _, err := authz.Verify(p, authz.StoreReencryptPairedConnections, r.tok); err != nil {
		return false, err
	}
	n, err := r.q.ReencryptPairedConnections(ctx, pggen.ReencryptPairedConnectionsParams{NewCt: newCiphertext, OldCt: oldCiphertext, ID: id})
	return n == 1, err
}
