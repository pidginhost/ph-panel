CREATE TABLE service_client_plans (
    client_id uuid NOT NULL REFERENCES service_clients(id) ON DELETE CASCADE,
    plan_id uuid NOT NULL REFERENCES plans(id) ON DELETE RESTRICT,
    PRIMARY KEY (client_id, plan_id)
);
