-- Every CSM finding used to open its own alert under a csm_<check> rule.
-- No evaluator rule owned those, so none ever resolved and each re-notified
-- forever. The csm_finding rule replaces them and opens its own alerts on
-- its first tick. The old rows are closed the way an operator silence
-- closes one: last_notified_at = resolved_at plus a silenced_reason keeps
-- ListPendingNotify from delivering a resolution for each of them.
UPDATE alerts
   SET resolved_at = NOW(),
       last_notified_at = NOW(),
       silenced_reason = 'superseded by the csm_finding rule'
 WHERE rule LIKE 'csm\_%'
   AND resolved_at IS NULL;
