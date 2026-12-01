CREATE TABLE operational_reports (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    report_date          date        NOT NULL UNIQUE,
    period_start         timestamptz NOT NULL,
    period_end           timestamptz NOT NULL,
    node_count           integer     NOT NULL DEFAULT 0,
    event_count          integer     NOT NULL DEFAULT 0,
    error_event_count    integer     NOT NULL DEFAULT 0,
    warning_event_count  integer     NOT NULL DEFAULT 0,
    unresolved_event_count integer   NOT NULL DEFAULT 0,
    service_down_count   integer     NOT NULL DEFAULT 0,
    backup_failure_count integer     NOT NULL DEFAULT 0,
    event_type_counts    jsonb       NOT NULL DEFAULT '{}',
    severity_counts      jsonb       NOT NULL DEFAULT '{}',
    generated_at         timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_operational_reports_date ON operational_reports(report_date DESC);
