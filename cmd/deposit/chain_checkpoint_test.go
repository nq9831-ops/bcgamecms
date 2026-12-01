package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const checkpointPath = "/v1/admin/deposit-addresses/checkpoint"

// setupCheckpoint reuses the address-import fixture (007 + 009 authorization)
// and layers the readiness tables from 010 on top.
func setupCheckpoint(t *testing.T, granted bool) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	h, pool := setupAddressImport(t)
	applyAddressImportMigration(t, pool, "010_chain_readiness.sql")
	if granted {
		grantAddressImport(t, pool)
	}
	return h, pool
}

func checkpointBody(tenant, chain string, height int64, hash, source string) string {
	return checkpointBodyJump(tenant, chain, height, hash, source, false)
}

func checkpointBodyJump(tenant, chain string, height int64, hash, source string, allowForwardJump bool) string {
	body, _ := json.Marshal(map[string]any{
		"tenant_id": tenant, "chain": chain, "height": height, "hash": hash,
		"source_ref": source, "allow_forward_jump": allowForwardJump,
	})
	return string(body)
}

const validCheckpointHash = "0x03d58E1375CDEB4D6B01E34E55E01b4C7a339949d38c9e6e44688776e71b6f8a"

func TestAdminChainCheckpointRequiresNamedOperator(t *testing.T) {
	h, _ := setupCheckpoint(t, true)
	for _, token := range []string{"", "wrong-token", cmdAdminToken} {
		rec := postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 100, validCheckpointHash, "cp"), token)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("token %q status = %d, want 401", token, rec.Code)
		}
	}
}

func TestAdminChainCheckpointDeniesUngrantedActor(t *testing.T) {
	h, pool := setupCheckpoint(t, false)
	if rec := postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 100, validCheckpointHash, "cp"), cmdOperator1Token); rec.Code != http.StatusForbidden {
		t.Fatalf("ungranted status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	// A grant for t1 never authorizes another tenant's cursor, and other actors
	// stay denied even after the (op1, t1) grant exists.
	grantAddressImport(t, pool)
	if rec := postBodyAs(t, h, checkpointPath, checkpointBody("t2", "trc20", 100, validCheckpointHash, "cp"), cmdOperator1Token); rec.Code != http.StatusForbidden {
		t.Fatalf("other tenant status = %d, want 403", rec.Code)
	}
	if rec := postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 100, validCheckpointHash, "cp"), cmdOperator2Token); rec.Code != http.StatusForbidden {
		t.Fatalf("ungranted actor status = %d, want 403", rec.Code)
	}
	var cursors, audits int
	if err := pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM chain_scan_cursors), (SELECT count(*) FROM chain_checkpoint_audits)`).Scan(&cursors, &audits); err != nil || cursors != 0 || audits != 0 {
		t.Fatalf("cursors=%d audits=%d err=%v; want 0/0", cursors, audits, err)
	}
}

func TestAdminChainCheckpointUpsertsCursorAndAudits(t *testing.T) {
	h, pool := setupCheckpoint(t, true)
	ctx := context.Background()
	rec := postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 12345, strings.ToUpper(validCheckpointHash), "offline-ledger-1"), cmdOperator1Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("first checkpoint status = %d: %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Overwrite bool   `json:"overwrite"`
		Height    int64  `json:"height"`
		Hash      string `json:"hash"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Overwrite || response.Height != 12345 || response.Hash != strings.ToLower(validCheckpointHash) {
		t.Fatalf("response = %+v, want insert with normalized hash", response)
	}
	var lastBlock int64
	var lastHash string
	if err := pool.QueryRow(ctx, `SELECT last_block, last_block_hash FROM chain_scan_cursors WHERE tenant_id='t1' AND chain='trc20'`).
		Scan(&lastBlock, &lastHash); err != nil {
		t.Fatal(err)
	}
	if lastBlock != 12345 || lastHash != strings.ToLower(validCheckpointHash) {
		t.Fatalf("cursor = %d/%q, want 12345/%q", lastBlock, lastHash, strings.ToLower(validCheckpointHash))
	}
	var actor, source, chain string
	var height int64
	var overwrite bool
	if err := pool.QueryRow(ctx, `SELECT actor, chain, height, hash, source_ref, overwrite FROM chain_checkpoint_audits`).
		Scan(&actor, &chain, &height, &lastHash, &source, &overwrite); err != nil {
		t.Fatal(err)
	}
	if actor != "op1" || chain != "trc20" || height != 12345 || source != "offline-ledger-1" || overwrite {
		t.Fatalf("audit = %q/%q/%d/%q/%q/%v", actor, chain, height, lastHash, source, overwrite)
	}

	// A second checkpoint overwrites the cursor and is audited as overwrite=true.
	// It is a forward jump (13000 > 12345), so it needs the explicit flag, and
	// the audit row records the overwritten old (height, hash).
	rec = postBodyAs(t, h, checkpointPath, checkpointBodyJump("t1", "trc20", 13000, validCheckpointHash, "offline-ledger-2", true), cmdOperator1Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("overwrite status = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || !response.Overwrite {
		t.Fatalf("overwrite response = %+v, err = %v", response, err)
	}
	if err := pool.QueryRow(ctx, `SELECT last_block, last_block_hash FROM chain_scan_cursors WHERE tenant_id='t1' AND chain='trc20'`).
		Scan(&lastBlock, &lastHash); err != nil || lastBlock != 13000 || lastHash != strings.ToLower(validCheckpointHash) {
		t.Fatalf("cursor after overwrite = %d/%q err=%v", lastBlock, lastHash, err)
	}
	var audits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM chain_checkpoint_audits WHERE overwrite`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("overwrite audits = %d err = %v; want 1", audits, err)
	}
	var prevHeight int64
	var prevHash string
	if err := pool.QueryRow(ctx, `SELECT prev_height, prev_hash FROM chain_checkpoint_audits WHERE source_ref='offline-ledger-2'`).
		Scan(&prevHeight, &prevHash); err != nil || prevHeight != 12345 || prevHash != strings.ToLower(validCheckpointHash) {
		t.Fatalf("overwrite audit prev = %d/%q err=%v; want 12345/%q", prevHeight, prevHash, err, strings.ToLower(validCheckpointHash))
	}
	// The first (insert) audit has no overwritten values.
	var heightNull, hashNull bool
	if err := pool.QueryRow(ctx, `SELECT prev_height IS NULL, prev_hash IS NULL FROM chain_checkpoint_audits WHERE source_ref='offline-ledger-1'`).
		Scan(&heightNull, &hashNull); err != nil || !heightNull || !hashNull {
		t.Fatalf("insert audit prev nulls = %v/%v err=%v; want true/true", heightNull, hashNull, err)
	}
}

// P2 前跳护栏：高于现有游标的检查点必须显式 allow_forward_jump；回退方向无条件
// 放行；两种覆盖都审计被覆盖的旧 (height, hash)，被拒的前跳不写任何行。
func TestAdminChainCheckpointForwardJumpGuard(t *testing.T) {
	h, pool := setupCheckpoint(t, true)
	ctx := context.Background()
	otherHash := "0x" + strings.Repeat("ab", 32)
	if rec := postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 100, validCheckpointHash, "cp-base"), cmdOperator1Token); rec.Code != http.StatusOK {
		t.Fatalf("baseline status = %d: %s", rec.Code, rec.Body.String())
	}

	rec := postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 5000, otherHash, "cp-jump"), cmdOperator1Token)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "100") {
		t.Fatalf("forward jump status = %d body=%s, want 400 naming the old height", rec.Code, rec.Body.String())
	}
	var lastBlock int64
	var audits int
	if err := pool.QueryRow(ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1' AND chain='trc20'`).Scan(&lastBlock); err != nil || lastBlock != 100 {
		t.Fatalf("cursor after rejected jump = %d err=%v; want 100", lastBlock, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM chain_checkpoint_audits`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audits after rejected jump = %d err=%v; want only the baseline", audits, err)
	}

	// Explicit confirmation releases the guard and audits the old values.
	if rec = postBodyAs(t, h, checkpointPath, checkpointBodyJump("t1", "trc20", 5000, otherHash, "cp-jump", true), cmdOperator1Token); rec.Code != http.StatusOK {
		t.Fatalf("confirmed jump status = %d: %s", rec.Code, rec.Body.String())
	}
	var prevHeight int64
	var prevHash string
	if err := pool.QueryRow(ctx, `SELECT prev_height, prev_hash FROM chain_checkpoint_audits WHERE source_ref='cp-jump'`).
		Scan(&prevHeight, &prevHash); err != nil || prevHeight != 100 || prevHash != strings.ToLower(validCheckpointHash) {
		t.Fatalf("jump audit prev = %d/%q err=%v; want 100/%q", prevHeight, prevHash, err, strings.ToLower(validCheckpointHash))
	}

	// Rewinding stays unconditional and audits the replaced forward anchor.
	if rec = postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 4000, validCheckpointHash, "cp-rewind"), cmdOperator1Token); rec.Code != http.StatusOK {
		t.Fatalf("rewind status = %d: %s", rec.Code, rec.Body.String())
	}
	if err := pool.QueryRow(ctx, `SELECT prev_height, prev_hash FROM chain_checkpoint_audits WHERE source_ref='cp-rewind'`).
		Scan(&prevHeight, &prevHash); err != nil || prevHeight != 5000 || prevHash != strings.ToLower(otherHash) {
		t.Fatalf("rewind audit prev = %d/%q err=%v; want 5000/%q", prevHeight, prevHash, err, strings.ToLower(otherHash))
	}
	if err := pool.QueryRow(ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1' AND chain='trc20'`).Scan(&lastBlock); err != nil || lastBlock != 4000 {
		t.Fatalf("cursor after rewind = %d err=%v; want 4000", lastBlock, err)
	}

	// Equal-height re-anchoring is not a forward jump and passes without the flag.
	if rec = postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 4000, otherHash, "cp-reattach"), cmdOperator1Token); rec.Code != http.StatusOK {
		t.Fatalf("equal height status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminChainCheckpointValidatesInput(t *testing.T) {
	h, pool := setupCheckpoint(t, true)
	for _, body := range []string{
		`{`,
		`{} {}`,
		`{}`,
		`{"tenant_id":"t1","height":100,"hash":"` + validCheckpointHash + `"}`,
		`{"tenant_id":"  ","chain":"trc20","height":100,"hash":"` + validCheckpointHash + `"}`,
		`{"tenant_id":"t1","chain":"erc20","height":100,"hash":"` + validCheckpointHash + `"}`,
		`{"tenant_id":"t1","chain":"TRC20","height":100,"hash":"` + validCheckpointHash + `"}`,
		`{"tenant_id":"t1","chain":"trc20","hash":"` + validCheckpointHash + `"}`,
		`{"tenant_id":"t1","chain":"trc20","height":0,"hash":"` + validCheckpointHash + `"}`,
		`{"tenant_id":"t1","chain":"trc20","height":-5,"hash":"` + validCheckpointHash + `"}`,
		`{"tenant_id":"t1","chain":"trc20","height":1.5,"hash":"` + validCheckpointHash + `"}`,
		`{"tenant_id":"t1","chain":"trc20","height":100,"hash":"deadbeef"}`,
		`{"tenant_id":"t1","chain":"trc20","height":100,"hash":"` + strings.Repeat("ab", 32) + `"}`,
		`{"tenant_id":"t1","chain":"trc20","height":100,"hash":"` + validCheckpointHash[:65] + `"}`,
		`{"tenant_id":"t1","chain":"trc20","height":100,"hash":"` + validCheckpointHash + `ab"}`,
		`{"tenant_id":"t1","chain":"trc20","height":100,"hash":"0xzz58E1375CDEB4D6B01E34E55E01b4C7a339949d38c9e6e44688776e71b6f8a"}`,
	} {
		if rec := postBodyAs(t, h, checkpointPath, body, cmdOperator1Token); rec.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400 for %s: %s", rec.Code, body, rec.Body.String())
		}
	}
	var cursors, audits int
	if err := pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM chain_scan_cursors), (SELECT count(*) FROM chain_checkpoint_audits)`).Scan(&cursors, &audits); err != nil || cursors != 0 || audits != 0 {
		t.Fatalf("cursors=%d audits=%d err=%v; invalid input must write nothing", cursors, audits, err)
	}
}

// The audit row and the cursor write commit together: an audit outage rolls the
// checkpoint back instead of leaving an untracked cursor.
func TestAdminChainCheckpointRollsBackOnAuditFailure(t *testing.T) {
	h, pool := setupCheckpoint(t, true)
	ctx := context.Background()
	if rec := postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 100, validCheckpointHash, "cp-1"), cmdOperator1Token); rec.Code != http.StatusOK {
		t.Fatalf("baseline checkpoint status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE chain_checkpoint_audits ADD CONSTRAINT cp_audits_broken CHECK (false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if rec := postBodyAs(t, h, checkpointPath, checkpointBodyJump("t1", "trc20", 200, validCheckpointHash, "cp-2", true), cmdOperator1Token); rec.Code != http.StatusInternalServerError {
		t.Fatalf("audit outage status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var lastBlock int64
	if err := pool.QueryRow(ctx, `SELECT last_block FROM chain_scan_cursors WHERE tenant_id='t1' AND chain='trc20'`).Scan(&lastBlock); err != nil {
		t.Fatal(err)
	}
	if lastBlock != 100 {
		t.Fatalf("cursor = %d, want the rolled-back baseline 100", lastBlock)
	}
}

// A fresh pool whose audit table is missing entirely must not leave a cursor.
func TestAdminChainCheckpointRollsBackInsertWithoutAudit(t *testing.T) {
	h, pool := setupCheckpoint(t, true)
	if _, err := pool.Exec(context.Background(), `DROP TABLE chain_checkpoint_audits`); err != nil {
		t.Fatal(err)
	}
	if rec := postBodyAs(t, h, checkpointPath, checkpointBody("t1", "trc20", 100, validCheckpointHash, "cp"), cmdOperator1Token); rec.Code != http.StatusInternalServerError {
		t.Fatalf("missing audit table status = %d, want 500", rec.Code)
	}
	var cursors int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM chain_scan_cursors`).Scan(&cursors); err != nil || cursors != 0 {
		t.Fatalf("cursors = %d err = %v; want 0 after rollback", cursors, err)
	}
}
