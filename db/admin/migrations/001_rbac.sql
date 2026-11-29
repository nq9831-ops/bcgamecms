BEGIN;

CREATE TABLE admin_users (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  username   text NOT NULL UNIQUE CHECK (username <> ''),
  status     smallint NOT NULL DEFAULT 1 CHECK (status IN (1, 2)),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE roles (
  id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  tenant_id text NOT NULL CHECK (tenant_id <> ''),
  code      text NOT NULL CHECK (code <> ''),
  name      text NOT NULL CHECK (name <> ''),
  UNIQUE (tenant_id, code)
);

CREATE TABLE permissions (
  code text PRIMARY KEY CHECK (code <> '')
);

CREATE TABLE role_permissions (
  role_id         bigint NOT NULL REFERENCES roles(id),
  permission_code text NOT NULL REFERENCES permissions(code),
  PRIMARY KEY (role_id, permission_code)
);

CREATE TABLE admin_user_roles (
  user_id    bigint NOT NULL REFERENCES admin_users(id),
  role_id    bigint NOT NULL REFERENCES roles(id),
  assigned_by text NOT NULL CHECK (assigned_by <> ''),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, role_id)
);

CREATE INDEX admin_user_roles_role_idx ON admin_user_roles (role_id);
CREATE INDEX roles_tenant_idx ON roles (tenant_id);

INSERT INTO permissions (code) VALUES
  ('diffs.read'), ('diffs.write'),
  ('withdrawals.read'), ('withdrawals.write'),
  ('kyc.read'), ('kyc.write'),
  ('risk.read'), ('risk.write'),
  ('rbac.read'), ('rbac.write'),
  ('reports.read'), ('reports.write'),
  ('tickets.read'), ('tickets.write');

COMMIT;
