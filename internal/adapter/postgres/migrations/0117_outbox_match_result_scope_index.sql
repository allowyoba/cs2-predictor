-- +goose Up
CREATE INDEX outbox_pending_match_result_scope_idx ON outbox_event(aggregate_id, event_type)
WHERE published_at IS NULL AND discarded_at IS NULL AND aggregate_type='MATCH_POLL'
  AND event_type IN ('telegram.match-result','telegram.result-recap');

-- +goose Down
DROP INDEX outbox_pending_match_result_scope_idx;
