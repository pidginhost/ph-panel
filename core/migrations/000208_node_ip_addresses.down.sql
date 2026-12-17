DROP TABLE IF EXISTS node_ip_addresses;
DROP FUNCTION IF EXISTS node_ip_address_released();
ALTER TABLE accounts DROP CONSTRAINT IF EXISTS accounts_id_node_id_key;
