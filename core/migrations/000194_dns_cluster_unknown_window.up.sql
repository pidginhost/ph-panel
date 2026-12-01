-- A poller running the previous panel version writes state and checked_at
-- without first_unknown_at. Every lease holder must advance the same window.
CREATE FUNCTION dns_cluster_zone_unknown_since() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state <> 'unknown' THEN
        NEW.first_unknown_at := NULL;
    ELSIF TG_OP = 'UPDATE' AND OLD.state = 'unknown' THEN
        NEW.first_unknown_at := COALESCE(OLD.first_unknown_at, OLD.checked_at);
    ELSE
        NEW.first_unknown_at := NEW.checked_at;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER dns_cluster_zone_unknown_since
    BEFORE INSERT OR UPDATE OF state ON dns_cluster_zone_health
    FOR EACH ROW EXECUTE FUNCTION dns_cluster_zone_unknown_since();

UPDATE dns_cluster_zone_health SET first_unknown_at = checked_at
 WHERE state = 'unknown' AND first_unknown_at IS NULL;
UPDATE dns_cluster_zone_health SET first_unknown_at = NULL
 WHERE state <> 'unknown' AND first_unknown_at IS NOT NULL;
