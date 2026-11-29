BEGIN;

CREATE TABLE admin_users (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  username   text NOT NULL UNIQUE CHECK (username <> ''),
  status     smallint NOT NULL DEFAULT 1 CHECK (status IN (1, 2)),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE roles (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id  text NOT NULL CHECK (tenant_id <> ''),
  code       text NOT NULL CHECK (code <> ''),
  name       text NOT NULL CHECK (name <> ''),
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, code),
  UNIQUE (id, tenant_id)
);

CREATE TABLE permissions (
  code text PRIMARY KEY CHECK (code <> '')
);

CREATE TABLE role_permissions (
  tenant_id       text NOT NULL,
  role_id         bigint NOT NULL,
  permission_code text NOT NULL,
  PRIMARY KEY (tenant_id, role_id, permission_code),
  FOREIGN KEY (role_id, tenant_id) REFERENCES roles(id, tenant_id),
  FOREIGN KEY (permission_code) REFERENCES permissions(code)
);

CREATE TABLE admin_user_roles (
  tenant_id      text NOT NULL,
  admin_user_id  bigint NOT NULL,
  role_id        bigint NOT NULL,
  PRIMARY KEY (tenant_id, admin_user_id, role_id),
  FOREIGN KEY (role_id, tenant_id) REFERENCES roles(id, tenant_id),
  FOREIGN KEY (admin_user_id) REFERENCES admin_users(id)
);

INSERT INTO permissions(code) VALUES
  ('diffs.view'), ('diffs.request_credit'), ('diffs.approve_credit'),
  ('diffs.reject'), ('diffs.close'),
  ('withdrawals.view'), ('withdrawals.approve'), ('withdrawals.reject'), ('withdrawals.payout'),
  ('kyc.view'), ('kyc.review'), ('kyc.files'),
  ('risk.rules.view'), ('risk.rules.manage'),
  ('rbac.view'), ('rbac.manage'),
  ('reports.view'), ('reports.manage'),
  ('tickets.view'), ('tickets.manage');

COMMIT;
