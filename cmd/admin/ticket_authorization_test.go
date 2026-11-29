package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	ticketAuthSupportSchema = "adm_w26_ticket_support"
	ticketAuthAdminSchema   = "adm_w26_ticket_admin"
	ticketAuthReportSchema  = "adm_w26_ticket_report"
	ticketAuthActor         = "ticket-operator"
)

func setupTicketAuthorizationHandler(t *testing.T) (*pgxpool.Pool, http.Handler) {
	t.Helper()
	clearAdminEnv(t)
	pool, err := pgxpool.New(context.Background(), defaultDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{ticketAuthSupportSchema, ticketAuthAdminSchema, ticketAuthReportSchema} {
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE; CREATE SCHEMA %q;`, schema, schema)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, schema := range []string{ticketAuthSupportSchema, ticketAuthAdminSchema, ticketAuthReportSchema} {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE;`, schema)); err != nil {
				t.Errorf("drop schema %s: %v", schema, err)
			}
		}
	})
	for _, migration := range []struct{ schema, path string }{
		{ticketAuthSupportSchema, "../../db/support/migrations/001_tickets.sql"},
		{ticketAuthAdminSchema, "../../db/admin/migrations/001_rbac.sql"},
		{ticketAuthReportSchema, "../../db/report/migrations/001_admin_audit_logs.sql"},
	} {
		applyCommandMigration(t, migration.schema, migration.path)
	}
	execCommandSQL(t, ticketAuthAdminSchema, `
		INSERT INTO admin_users (id, username, status) OVERRIDING SYSTEM VALUE VALUES (1, 'ticket-operator', 1);
		INSERT INTO roles (id, tenant_id, code, name) OVERRIDING SYSTEM VALUE VALUES (1, 't1', 'ticket-agent', 'Ticket Agent');
		INSERT INTO role_permissions (tenant_id, role_id, permission_code) VALUES ('t1', 1, 'tickets.view'), ('t1', 1, 'tickets.manage');
		INSERT INTO admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ('t1', 1, 1);`)
	execCommandSQL(t, ticketAuthSupportSchema, `
		INSERT INTO tickets (id, ticket_no, tenant_id, user_id, type, status, priority, subject, description)
		VALUES
			('ticket-t1', 'T-t1', 't1', 'u1', 'deposit', 1, 2, 't1 subject', 't1 description'),
			('ticket-t2', 'T-t2', 't2', 'u2', 'deposit', 1, 2, 't2 subject', 't2 description');`)
	cfg := serviceConfig{
		Version: 1, ListenAddress: "127.0.0.1:18080", AdminToken: adminToken, AdminActor: ticketAuthActor,
		DatabaseURL: defaultDatabaseURL, PayoutChannels: "sandbox",
		Schemas: schemaConfig{
			Deposit: "adm_w26_ticket_deposit", Withdraw: "adm_w26_ticket_withdraw", Recon: "adm_w26_ticket_recon",
			Ledger: "adm_w26_ticket_ledger", Game: "adm_w26_ticket_game", Auth: "adm_w26_ticket_auth",
			Admin: ticketAuthAdminSchema, Risk: "adm_w26_ticket_risk", Support: ticketAuthSupportSchema, Report: ticketAuthReportSchema,
		},
	}
	handler, err := newHandler(cfg, pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closer, ok := handler.(io.Closer); ok {
			_ = closer.Close()
		}
	})
	return pool, handler
}

func TestAdminTicketRoutesEnforceTenantOwnership(t *testing.T) {
	pool, handler := setupTicketAuthorizationHandler(t)
	token := "Bearer " + adminToken
	for _, tc := range []requestCase{
		{method: http.MethodGet, target: "/v1/admin/tickets/ticket-t2?tenant_id=t1", authorization: token},
		{method: http.MethodPatch, target: "/v1/admin/tickets/ticket-t2?tenant_id=t1", body: `{"status":2}`, authorization: token},
		{method: http.MethodPost, target: "/v1/admin/tickets/ticket-t2/messages?tenant_id=t1", body: `{"body":"cross tenant"}`, authorization: token},
		{method: http.MethodGet, target: "/v1/admin/tickets/missing?tenant_id=t1", authorization: token},
	} {
		rec := serveCommandRequest(t, handler, tc)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d, want 404; body=%s", tc.method, tc.target, rec.Code, rec.Body.String())
		}
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		decodeCommandJSON(t, rec, &envelope)
		if envelope.Error.Code == "" || envelope.Error.Message != "ticket not found" {
			t.Fatalf("ticket not-found envelope = %+v; body=%s", envelope, rec.Body.String())
		}
	}
	var status int
	var messages int
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT status, (SELECT count(*) FROM %q.ticket_messages WHERE ticket_id='ticket-t2') FROM %q.tickets WHERE id='ticket-t2'`, ticketAuthSupportSchema, ticketAuthSupportSchema)).Scan(&status, &messages); err != nil {
		t.Fatal(err)
	}
	if status != 1 || messages != 0 {
		t.Fatalf("cross-tenant requests mutated t2 ticket: status=%d messages=%d", status, messages)
	}

	for _, tc := range []struct {
		method string
		target string
		body   string
		want   int
	}{
		{method: http.MethodGet, target: "/v1/admin/tickets/ticket-t1?tenant_id=t1", want: http.StatusOK},
		{method: http.MethodPatch, target: "/v1/admin/tickets/ticket-t1?tenant_id=t1", body: `{"status":2}`, want: http.StatusOK},
		{method: http.MethodPost, target: "/v1/admin/tickets/ticket-t1/messages?tenant_id=t1", body: `{"body":"same tenant"}`, want: http.StatusCreated},
	} {
		rec := serveCommandRequest(t, handler, requestCase{method: tc.method, target: tc.target, body: tc.body, authorization: token})
		if rec.Code != tc.want {
			t.Fatalf("same-tenant %s %s = %d, want %d; body=%s", tc.method, tc.target, rec.Code, tc.want, rec.Body.String())
		}
	}
}

func TestAdminTicketCreateUsesAuthorizedTenant(t *testing.T) {
	pool, handler := setupTicketAuthorizationHandler(t)
	token := "Bearer " + adminToken
	conflict := serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: "/v1/admin/tickets?tenant_id=t1", authorization: token,
		body: `{"tenant_id":"t2","user_id":"u2","type":"deposit","subject":"conflict","description":"must not persist"}`,
	})
	if conflict.Code != http.StatusBadRequest {
		t.Fatalf("conflicting ticket create = %d, want 400; body=%s", conflict.Code, conflict.Body.String())
	}
	var count int
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT count(*) FROM %q.tickets`, ticketAuthSupportSchema)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("conflicting ticket create persisted a ticket: count=%d", count)
	}

	created := serveCommandRequest(t, handler, requestCase{
		method: http.MethodPost, target: "/v1/admin/tickets?tenant_id=t1", authorization: token,
		body: `{"user_id":"u1","type":"deposit","subject":"query tenant","description":"uses authorized tenant"}`,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("query-tenant ticket create = %d, want 201; body=%s", created.Code, created.Body.String())
	}
	var ticket struct {
		ID       string `json:"id"`
		TenantID string `json:"tenant_id"`
	}
	decodeCommandJSON(t, created, &ticket)
	if ticket.TenantID != "t1" || ticket.ID == "" {
		t.Fatalf("created ticket = %+v, want t1 tenant and non-empty id", ticket)
	}
	var storedTenant string
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT tenant_id FROM %q.tickets WHERE id=$1`, ticketAuthSupportSchema), ticket.ID).Scan(&storedTenant); err != nil {
		t.Fatal(err)
	}
	if storedTenant != "t1" {
		t.Fatalf("stored ticket tenant = %q, want t1", storedTenant)
	}
}
