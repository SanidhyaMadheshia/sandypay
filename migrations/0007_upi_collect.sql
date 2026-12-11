-- Phase 5: UPI collect. "intent" = customer pays now; "collect" = merchant requests, customer approves in the app.
ALTER TABLE payments ADD COLUMN flow TEXT NOT NULL DEFAULT 'intent' CHECK (flow IN ('intent', 'collect'));
CREATE INDEX payments_collect_pending ON payments (vpa) WHERE flow = 'collect' AND status = 'pending';