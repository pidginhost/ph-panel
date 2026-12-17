-- No FK: retired addresses must remain recognizable after removal.
CREATE TABLE service_node_addresses (
 node_id UUID NOT NULL, hostname TEXT NOT NULL, address TEXT NOT NULL,
 last_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY(node_id,address)
);
CREATE FUNCTION service_save_node_addresses() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.node_type='static' AND OLD.status='active' AND OLD.revoked_at IS NULL THEN
  INSERT INTO service_node_addresses(node_id,hostname,address,last_seen)
  SELECT DISTINCT OLD.id,OLD.hostname,addr,now()
  FROM unnest(ARRAY[OLD.ip_address,OLD.ipv6_address]) addr
  WHERE addr<>''
  ON CONFLICT(node_id,address) DO UPDATE SET last_seen=excluded.last_seen, hostname=excluded.hostname;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER service_address_change
 AFTER UPDATE OF ip_address,ipv6_address,node_type,hostname,revoked_at,status OR DELETE ON nodes
 FOR EACH ROW EXECUTE FUNCTION service_save_node_addresses();

-- A service identity must never acquire a usable password or a real mailbox.
CREATE FUNCTION service_guard_login() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF (NEW.password_hash IS DISTINCT FROM OLD.password_hash OR NEW.email IS DISTINCT FROM OLD.email OR
     NEW.username IS DISTINCT FROM OLD.username OR NEW.role IS DISTINCT FROM OLD.role)
 AND EXISTS (SELECT 1 FROM accounts a JOIN service_accounts s ON s.account_id=a.id WHERE a.user_id=OLD.id)
 THEN RAISE EXCEPTION 'service identity is managed by billing' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER service_identity BEFORE UPDATE OF password_hash,email,username,role ON users
 FOR EACH ROW EXECUTE FUNCTION service_guard_login();
