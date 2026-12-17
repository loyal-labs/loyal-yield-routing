package agentmcp

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PGStore struct {
	pool *pgxpool.Pool
}

func NewPGStore(pool *pgxpool.Pool) *PGStore {
	if pool == nil {
		return nil
	}
	return &PGStore{pool: pool}
}

func (s *PGStore) withReadTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = 10000"); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PGStore) withWriteTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = 10000"); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PGStore) UpsertOAuthClient(ctx context.Context, client OAuthClient) error {
	uris, err := json.Marshal(client.RedirectURIs)
	if err != nil {
		return err
	}
	meta := client.MetadataJSON
	if len(meta) == 0 {
		meta = []byte("{}")
	}
	var secretHash *string
	if client.ClientSecretHashSHA256 != "" {
		v := client.ClientSecretHashSHA256
		secretHash = &v
	}
	return s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_oauth_clients (
				client_id, registration_kind, client_name, redirect_uris,
				token_endpoint_auth_method, client_secret_hash_sha256,
				metadata_json, metadata_fetched_at, updated_at
			) VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7::jsonb, $8, now())
			ON CONFLICT (client_id) DO UPDATE SET
				client_name = EXCLUDED.client_name,
				redirect_uris = EXCLUDED.redirect_uris,
				token_endpoint_auth_method = EXCLUDED.token_endpoint_auth_method,
				metadata_json = EXCLUDED.metadata_json,
				metadata_fetched_at = EXCLUDED.metadata_fetched_at,
				updated_at = now()
		`, client.ClientID, client.RegistrationKind, client.ClientName, string(uris),
			client.TokenEndpointAuthMethod, secretHash, string(meta), client.MetadataFetchedAt)
		return err
	})
}

func (s *PGStore) GetOAuthClient(ctx context.Context, clientID string) (OAuthClient, error) {
	var out OAuthClient
	var urisRaw, metaRaw []byte
	var secretHash *string
	err := s.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT client_id, registration_kind, client_name, redirect_uris,
			       token_endpoint_auth_method, client_secret_hash_sha256,
			       metadata_json, metadata_fetched_at, created_at, updated_at
			FROM agent_oauth_clients
			WHERE client_id = $1
		`, clientID).Scan(
			&out.ClientID, &out.RegistrationKind, &out.ClientName, &urisRaw,
			&out.TokenEndpointAuthMethod, &secretHash, &metaRaw,
			&out.MetadataFetchedAt, &out.CreatedAt, &out.UpdatedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthClient{}, ErrNotFound
	}
	if err != nil {
		return OAuthClient{}, err
	}
	if secretHash != nil {
		out.ClientSecretHashSHA256 = *secretHash
	}
	_ = json.Unmarshal(urisRaw, &out.RedirectURIs)
	out.MetadataJSON = metaRaw
	return out, nil
}

func scanGrant(row pgx.Row) (Grant, error) {
	var g Grant
	var scopesRaw, guardRaw []byte
	err := row.Scan(
		&g.ID, &g.UserID, &g.WalletAddress, &g.SettingsPDA, &g.ClientID,
		&g.Name, &g.Assistant, &g.AuthKind, &scopesRaw, &g.Status,
		&guardRaw, &g.LastUsedAt, &g.ExpiresAt, &g.RevokedAt, &g.CreatedAt, &g.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	_ = json.Unmarshal(scopesRaw, &g.Scopes)
	_ = json.Unmarshal(guardRaw, &g.Guardrails)
	return g, nil
}

func (s *PGStore) CreateGrant(ctx context.Context, grant Grant) (Grant, error) {
	scopesRaw, err := json.Marshal(NormalizeScopes(grant.Scopes))
	if err != nil {
		return Grant{}, err
	}
	guardRaw, err := json.Marshal(grant.Guardrails)
	if err != nil {
		return Grant{}, err
	}
	var out Grant
	err = s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			INSERT INTO agent_grants (
				user_id, wallet_address, settings_pda, client_id, name,
				assistant, auth_kind, scopes, status, guardrails_json,
				last_used_at, expires_at
			) VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8::jsonb, 'active', $9::jsonb,
				now(), $10
			)
			RETURNING id::text, user_id::text, wallet_address, settings_pda, client_id,
			          name, assistant, auth_kind, scopes, status,
			          guardrails_json, last_used_at, expires_at, revoked_at, created_at, updated_at
		`, grant.UserID, grant.WalletAddress, grant.SettingsPDA, grant.ClientID, grant.Name,
			grant.Assistant, grant.AuthKind, string(scopesRaw), string(guardRaw), grant.ExpiresAt)
		var scanErr error
		out, scanErr = scanGrant(row)
		return scanErr
	})
	return out, err
}

func (s *PGStore) GetGrant(ctx context.Context, id string) (Grant, error) {
	var out Grant
	err := s.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			SELECT id::text, user_id::text, wallet_address, settings_pda, client_id,
			       name, assistant, auth_kind, scopes, status,
			       guardrails_json, last_used_at, expires_at, revoked_at, created_at, updated_at
			FROM agent_grants
			WHERE id = $1::uuid
		`, id)
		var scanErr error
		out, scanErr = scanGrant(row)
		return scanErr
	})
	return out, err
}

func (s *PGStore) ListGrantsByWallet(ctx context.Context, wallet string) ([]Grant, error) {
	out := make([]Grant, 0)
	err := s.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, user_id::text, wallet_address, settings_pda, client_id,
			       name, assistant, auth_kind, scopes, status,
			       guardrails_json, last_used_at, expires_at, revoked_at, created_at, updated_at
			FROM agent_grants
			WHERE wallet_address = $1 AND status <> 'revoked'
			ORDER BY created_at DESC
		`, wallet)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			g, err := scanGrant(rows)
			if err != nil {
				return err
			}
			out = append(out, g)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGStore) TouchGrant(ctx context.Context, id string, usedAt time.Time) error {
	return s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE agent_grants SET last_used_at = $2, updated_at = $2
			WHERE id = $1::uuid
		`, id, usedAt)
		return err
	})
}

func (s *PGStore) SetGrantStatus(ctx context.Context, wallet, id, status string, now time.Time) (Grant, error) {
	var out Grant
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var revokedAt *time.Time
		if status == "revoked" {
			ts := now
			revokedAt = &ts
		}
		row := tx.QueryRow(ctx, `
			UPDATE agent_grants
			SET status = $3,
			    revoked_at = COALESCE($4, revoked_at),
			    updated_at = $5
			WHERE id = $1::uuid AND ($2 = '' OR wallet_address = $2)
			RETURNING id::text, user_id::text, wallet_address, settings_pda, client_id,
			          name, assistant, auth_kind, scopes, status,
			          guardrails_json, last_used_at, expires_at, revoked_at, created_at, updated_at
		`, id, wallet, status, revokedAt, now)
		var scanErr error
		out, scanErr = scanGrant(row)
		if scanErr != nil {
			return scanErr
		}
		if status == "revoked" {
			if _, err := tx.Exec(ctx, `UPDATE agent_refresh_tokens SET revoked_at = COALESCE(revoked_at, $2) WHERE grant_id = $1::uuid`, id, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_api_keys SET revoked_at = COALESCE(revoked_at, $2) WHERE grant_id = $1::uuid`, id, now); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func (s *PGStore) SetAllGrantsStatus(ctx context.Context, wallet, fromStatus, toStatus string, now time.Time) (int, error) {
	var affected int
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE agent_grants
			SET status = $3, updated_at = $4
			WHERE wallet_address = $1 AND status = $2
		`, wallet, fromStatus, toStatus, now)
		if err != nil {
			return err
		}
		affected = int(tag.RowsAffected())
		return nil
	})
	return affected, err
}

func (s *PGStore) UpdateGrantGuardrails(ctx context.Context, wallet, id string, guardrails Guardrails, now time.Time) (Grant, error) {
	raw, err := json.Marshal(guardrails)
	if err != nil {
		return Grant{}, err
	}
	var out Grant
	err = s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			UPDATE agent_grants
			SET guardrails_json = $3::jsonb, updated_at = $4
			WHERE id = $1::uuid AND wallet_address = $2
			RETURNING id::text, user_id::text, wallet_address, settings_pda, client_id,
			          name, assistant, auth_kind, scopes, status,
			          guardrails_json, last_used_at, expires_at, revoked_at, created_at, updated_at
		`, id, wallet, string(raw), now)
		var scanErr error
		out, scanErr = scanGrant(row)
		return scanErr
	})
	return out, err
}

func (s *PGStore) CreateAuthCode(ctx context.Context, code AuthCode) error {
	scopesRaw, err := json.Marshal(code.Scopes)
	if err != nil {
		return err
	}
	return s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_oauth_codes (
				code_hash_sha256, grant_id, client_id, redirect_uri,
				code_challenge, resource, scopes, expires_at
			) VALUES ($1, $2::uuid, $3, $4, $5, $6, $7::jsonb, $8)
		`, code.CodeHashSHA256, code.GrantID, code.ClientID, code.RedirectURI,
			code.CodeChallenge, code.Resource, string(scopesRaw), code.ExpiresAt)
		return err
	})
}

func (s *PGStore) ConsumeAuthCode(ctx context.Context, codeHash string, now time.Time) (AuthCode, error) {
	var out AuthCode
	var scopesRaw []byte
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT code_hash_sha256, grant_id::text, client_id, redirect_uri,
			       code_challenge, resource, scopes, expires_at, consumed_at, created_at
			FROM agent_oauth_codes
			WHERE code_hash_sha256 = $1
			FOR UPDATE
		`, codeHash).Scan(
			&out.CodeHashSHA256, &out.GrantID, &out.ClientID, &out.RedirectURI,
			&out.CodeChallenge, &out.Resource, &scopesRaw, &out.ExpiresAt,
			&out.ConsumedAt, &out.CreatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if out.ConsumedAt != nil {
			return ErrAlreadyConsumed
		}
		if !now.Before(out.ExpiresAt) {
			return ErrExpired
		}
		_, err = tx.Exec(ctx, `UPDATE agent_oauth_codes SET consumed_at = $2 WHERE code_hash_sha256 = $1`, codeHash, now)
		if err != nil {
			return err
		}
		ts := now
		out.ConsumedAt = &ts
		return nil
	})
	if err != nil {
		return AuthCode{}, err
	}
	_ = json.Unmarshal(scopesRaw, &out.Scopes)
	return out, nil
}

func (s *PGStore) CreateRefreshToken(ctx context.Context, tok RefreshToken) error {
	return s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_refresh_tokens (
				token_hash_sha256, grant_id, family_id, resource, expires_at
			) VALUES ($1, $2::uuid, $3::uuid, $4, $5)
		`, tok.TokenHashSHA256, tok.GrantID, tok.FamilyID, tok.Resource, tok.ExpiresAt)
		return err
	})
}

func (s *PGStore) RotateRefreshToken(ctx context.Context, oldHash string, next RefreshToken, now time.Time) (RefreshToken, error) {
	var cur RefreshToken
	var replayed bool
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT token_hash_sha256, grant_id::text, family_id::text, resource,
			       expires_at, rotated_at, revoked_at, created_at
			FROM agent_refresh_tokens
			WHERE token_hash_sha256 = $1
			FOR UPDATE
		`, oldHash).Scan(
			&cur.TokenHashSHA256, &cur.GrantID, &cur.FamilyID, &cur.Resource,
			&cur.ExpiresAt, &cur.RotatedAt, &cur.RevokedAt, &cur.CreatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.RotatedAt != nil {
			replayed = true
			if _, err := tx.Exec(ctx, `UPDATE agent_refresh_tokens SET revoked_at = COALESCE(revoked_at, $2) WHERE family_id = $1::uuid`, cur.FamilyID, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_grants SET status = 'revoked', revoked_at = COALESCE(revoked_at, $2), updated_at = $2 WHERE id = $1::uuid`, cur.GrantID, now); err != nil {
				return err
			}
			return nil
		}
		if cur.RevokedAt != nil {
			return ErrGrantInactive
		}
		if !now.Before(cur.ExpiresAt) {
			return ErrExpired
		}
		if next.GrantID == "" {
			next.GrantID = cur.GrantID
		}
		if next.FamilyID == "" {
			next.FamilyID = cur.FamilyID
		}
		if next.Resource == "" {
			next.Resource = cur.Resource
		}
		var grantExpires time.Time
		if err := tx.QueryRow(ctx, `SELECT expires_at FROM agent_grants WHERE id = $1::uuid`, cur.GrantID).Scan(&grantExpires); err == nil && grantExpires.Before(next.ExpiresAt) {
			next.ExpiresAt = grantExpires
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_refresh_tokens SET rotated_at = $2 WHERE token_hash_sha256 = $1`, oldHash, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO agent_refresh_tokens (
				token_hash_sha256, grant_id, family_id, resource, expires_at
			) VALUES ($1, $2::uuid, $3::uuid, $4, $5)
		`, next.TokenHashSHA256, next.GrantID, next.FamilyID, next.Resource, next.ExpiresAt)
		return err
	})
	if err != nil {
		return RefreshToken{}, err
	}
	if replayed {
		return RefreshToken{}, ErrRefreshTokenReplay
	}
	return cur, nil
}

func (s *PGStore) RevokeRefreshTokenByHash(ctx context.Context, tokenHash string, now time.Time) (string, error) {
	var grantID string
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT grant_id::text FROM agent_refresh_tokens WHERE token_hash_sha256 = $1
		`, tokenHash).Scan(&grantID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_refresh_tokens SET revoked_at = COALESCE(revoked_at, $2) WHERE grant_id = $1::uuid`, grantID, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE agent_grants SET status = 'revoked', revoked_at = COALESCE(revoked_at, $2), updated_at = $2 WHERE id = $1::uuid`, grantID, now)
		return err
	})
	return grantID, err
}

func (s *PGStore) CreateAPIKey(ctx context.Context, key APIKey) (APIKey, error) {
	var out APIKey
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO agent_api_keys (grant_id, key_prefix, key_hash_sha256, last_used_at, expires_at)
			VALUES ($1::uuid, $2, $3, now(), $4)
			RETURNING id::text, grant_id::text, key_prefix, key_hash_sha256, last_used_at, expires_at, revoked_at, created_at
		`, key.GrantID, key.KeyPrefix, key.KeyHashSHA256, key.ExpiresAt).Scan(
			&out.ID, &out.GrantID, &out.KeyPrefix, &out.KeyHashSHA256,
			&out.LastUsedAt, &out.ExpiresAt, &out.RevokedAt, &out.CreatedAt,
		)
	})
	return out, err
}

func (s *PGStore) LookupAPIKeyByHash(ctx context.Context, keyHash string) (APIKey, Grant, error) {
	var k APIKey
	var g Grant
	var scopesRaw, guardRaw []byte
	err := s.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT k.id::text, k.grant_id::text, k.key_prefix, k.key_hash_sha256,
			       k.last_used_at, k.expires_at, k.revoked_at, k.created_at,
			       g.id::text, g.user_id::text, g.wallet_address, g.settings_pda, g.client_id,
			       g.name, g.assistant, g.auth_kind, g.scopes, g.status,
			       g.guardrails_json, g.last_used_at, g.expires_at, g.revoked_at, g.created_at, g.updated_at
			FROM agent_api_keys k
			JOIN agent_grants g ON g.id = k.grant_id
			WHERE k.key_hash_sha256 = $1
		`, keyHash).Scan(
			&k.ID, &k.GrantID, &k.KeyPrefix, &k.KeyHashSHA256,
			&k.LastUsedAt, &k.ExpiresAt, &k.RevokedAt, &k.CreatedAt,
			&g.ID, &g.UserID, &g.WalletAddress, &g.SettingsPDA, &g.ClientID,
			&g.Name, &g.Assistant, &g.AuthKind, &scopesRaw, &g.Status,
			&guardRaw, &g.LastUsedAt, &g.ExpiresAt, &g.RevokedAt, &g.CreatedAt, &g.UpdatedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return APIKey{}, Grant{}, ErrNotFound
	}
	if err != nil {
		return APIKey{}, Grant{}, err
	}
	_ = json.Unmarshal(scopesRaw, &g.Scopes)
	_ = json.Unmarshal(guardRaw, &g.Guardrails)
	return k, g, nil
}

func (s *PGStore) TouchAPIKey(ctx context.Context, keyID string, usedAt time.Time) error {
	return s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_api_keys SET last_used_at = $2 WHERE id = $1::uuid`, keyID, usedAt)
		return err
	})
}

func (s *PGStore) RevokeAPIKeysByGrant(ctx context.Context, grantID string, now time.Time) error {
	return s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_api_keys SET revoked_at = COALESCE(revoked_at, $2) WHERE grant_id = $1::uuid`, grantID, now)
		return err
	})
}

func scanPairing(row pgx.Row) (PairingSession, error) {
	var p PairingSession
	var scopesRaw []byte
	err := row.Scan(
		&p.ID, &p.DeviceCodeHashSHA256, &p.UserCode, &p.AgentName,
		&scopesRaw, &p.Status, &p.GrantID, &p.ApprovedByWallet,
		&p.ExpiresAt, &p.LastPolledAt, &p.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return PairingSession{}, ErrNotFound
	}
	if err != nil {
		return PairingSession{}, err
	}
	_ = json.Unmarshal(scopesRaw, &p.RequestedScopes)
	return p, nil
}

func (s *PGStore) CreatePairingSession(ctx context.Context, session PairingSession) (PairingSession, error) {
	scopesRaw, err := json.Marshal(NormalizeScopes(session.RequestedScopes))
	if err != nil {
		return PairingSession{}, err
	}
	var out PairingSession
	err = s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			INSERT INTO agent_pairing_sessions (
				device_code_hash_sha256, user_code, agent_name, requested_scopes, status, expires_at
			) VALUES ($1, $2, $3, $4::jsonb, 'pending', $5)
			RETURNING id::text, device_code_hash_sha256, user_code, agent_name,
			          requested_scopes, status, grant_id::text, approved_by_wallet,
			          expires_at, last_polled_at, created_at
		`, session.DeviceCodeHashSHA256, session.UserCode, session.AgentName, string(scopesRaw), session.ExpiresAt)
		var scanErr error
		out, scanErr = scanPairing(row)
		return scanErr
	})
	return out, err
}

func (s *PGStore) GetPairingByDeviceHash(ctx context.Context, deviceHash string) (PairingSession, error) {
	var out PairingSession
	err := s.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			SELECT id::text, device_code_hash_sha256, user_code, agent_name,
			       requested_scopes, status, grant_id::text, approved_by_wallet,
			       expires_at, last_polled_at, created_at
			FROM agent_pairing_sessions WHERE device_code_hash_sha256 = $1
		`, deviceHash)
		var scanErr error
		out, scanErr = scanPairing(row)
		return scanErr
	})
	return out, err
}

func (s *PGStore) GetPairingByUserCode(ctx context.Context, userCode string) (PairingSession, error) {
	var out PairingSession
	err := s.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			SELECT id::text, device_code_hash_sha256, user_code, agent_name,
			       requested_scopes, status, grant_id::text, approved_by_wallet,
			       expires_at, last_polled_at, created_at
			FROM agent_pairing_sessions WHERE user_code = $1
		`, NormalizeUserCode(userCode))
		var scanErr error
		out, scanErr = scanPairing(row)
		return scanErr
	})
	return out, err
}

func (s *PGStore) TouchPairingPoll(ctx context.Context, id string, polledAt time.Time) error {
	return s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_pairing_sessions SET last_polled_at = $2 WHERE id = $1::uuid`, id, polledAt)
		return err
	})
}

func (s *PGStore) ApprovePairingSession(ctx context.Context, userCode, wallet, grantID string) (PairingSession, error) {
	var out PairingSession
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			UPDATE agent_pairing_sessions
			SET status = 'approved', grant_id = $3::uuid, approved_by_wallet = $2
			WHERE user_code = $1 AND status = 'pending' AND expires_at > now()
			RETURNING id::text, device_code_hash_sha256, user_code, agent_name,
			          requested_scopes, status, grant_id::text, approved_by_wallet,
			          expires_at, last_polled_at, created_at
		`, NormalizeUserCode(userCode), wallet, grantID)
		var scanErr error
		out, scanErr = scanPairing(row)
		return scanErr
	})
	return out, err
}

func (s *PGStore) DenyPairingSession(ctx context.Context, userCode, wallet string) (PairingSession, error) {
	var out PairingSession
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			UPDATE agent_pairing_sessions
			SET status = 'denied', approved_by_wallet = $2
			WHERE user_code = $1 AND status = 'pending'
			RETURNING id::text, device_code_hash_sha256, user_code, agent_name,
			          requested_scopes, status, grant_id::text, approved_by_wallet,
			          expires_at, last_polled_at, created_at
		`, NormalizeUserCode(userCode), wallet)
		var scanErr error
		out, scanErr = scanPairing(row)
		return scanErr
	})
	return out, err
}

func (s *PGStore) ConsumePairingSession(ctx context.Context, deviceHash string, now time.Time) (PairingSession, error) {
	var out PairingSession
	err := s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			SELECT id::text, device_code_hash_sha256, user_code, agent_name,
			       requested_scopes, status, grant_id::text, approved_by_wallet,
			       expires_at, last_polled_at, created_at
			FROM agent_pairing_sessions WHERE device_code_hash_sha256 = $1
			FOR UPDATE
		`, deviceHash)
		var scanErr error
		out, scanErr = scanPairing(row)
		if scanErr != nil {
			return scanErr
		}
		if !now.Before(out.ExpiresAt) {
			_, _ = tx.Exec(ctx, `UPDATE agent_pairing_sessions SET status = 'expired' WHERE id = $1::uuid`, out.ID)
			return ErrExpired
		}
		if out.Status != "approved" {
			return ErrAlreadyConsumed
		}
		_, err := tx.Exec(ctx, `UPDATE agent_pairing_sessions SET status = 'consumed' WHERE id = $1::uuid`, out.ID)
		if err != nil {
			return err
		}
		out.Status = "consumed"
		return nil
	})
	return out, err
}

func (s *PGStore) AppendAuditEvent(ctx context.Context, ev AuditEvent) error {
	detailRaw, err := json.Marshal(ev.Detail)
	if err != nil || len(detailRaw) == 0 || string(detailRaw) == "null" {
		detailRaw = []byte("{}")
	}
	var toolName *string
	if ev.ToolName != "" {
		v := ev.ToolName
		toolName = &v
	}
	return s.withWriteTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_audit_events (
				grant_id, wallet_address, assistant, event_kind, tool_name, outcome, detail_json
			) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7::jsonb)
		`, ev.GrantID, ev.WalletAddress, ev.Assistant, ev.EventKind, toolName, ev.Outcome, string(detailRaw))
		return err
	})
}

func (s *PGStore) ListAuditEventsByWallet(ctx context.Context, wallet string, limit int) ([]AuditEvent, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	out := make([]AuditEvent, 0, limit)
	err := s.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, grant_id::text, wallet_address, assistant,
			       event_kind, tool_name, outcome, detail_json, created_at
			FROM agent_audit_events
			WHERE wallet_address = $1
			ORDER BY created_at DESC
			LIMIT $2
		`, wallet, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev AuditEvent
			var tool *string
			var detailRaw []byte
			if err := rows.Scan(&ev.ID, &ev.GrantID, &ev.WalletAddress, &ev.Assistant, &ev.EventKind, &tool, &ev.Outcome, &detailRaw, &ev.CreatedAt); err != nil {
				return err
			}
			if tool != nil {
				ev.ToolName = *tool
			}
			_ = json.Unmarshal(detailRaw, &ev.Detail)
			out = append(out, ev)
		}
		return rows.Err()
	})
	return out, err
}
