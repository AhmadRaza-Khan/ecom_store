-- Tax invoices and credit notes (specs 15 §2–§4): issued per order when it
-- is paid (or fulfilled, or by hand), numbered without gaps per series,
-- immutable once issued (corrections are credit notes), rendered from a
-- Liquid template to PDF. E-invoicing (ZATCA, Peppol) submissions are
-- tracked per invoice.

-- +goose Up
CREATE TABLE invoice_settings (
  store_id      uuid PRIMARY KEY REFERENCES stores (id),
  issue_on      text NOT NULL DEFAULT 'paid' CHECK (issue_on IN ('paid', 'fulfilled', 'manual')),
  email_customer boolean NOT NULL DEFAULT true,
  template      text,                          -- Liquid; NULL: the default template
  notes         text NOT NULL DEFAULT '' CHECK (length(notes) <= 2000), -- printed under the totals
  bilingual     boolean NOT NULL DEFAULT true, -- English and Arabic labels
  updated_at    timestamptz NOT NULL DEFAULT now(),
  version       integer NOT NULL DEFAULT 1
);
CREATE TRIGGER invoice_settings_set_updated_at BEFORE UPDATE ON invoice_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- One gapless counter per store and kind; the row is locked while an
-- invoice takes its number, in the same transaction.
CREATE TABLE invoice_series (
  store_id    uuid NOT NULL REFERENCES stores (id),
  kind        text NOT NULL CHECK (kind IN ('invoice', 'credit_note')),
  prefix      text NOT NULL CHECK (length(prefix) BETWEEN 1 AND 20), -- "INV-{year}-"
  next_number bigint NOT NULL DEFAULT 1 CHECK (next_number > 0),
  PRIMARY KEY (store_id, kind)
);

CREATE TABLE invoices (
  store_id         uuid NOT NULL REFERENCES stores (id),
  id               uuid NOT NULL,
  kind             text NOT NULL CHECK (kind IN ('invoice', 'credit_note')),
  number           text NOT NULL,
  sequence         bigint NOT NULL,
  order_id         uuid NOT NULL,
  refund_id        uuid,                 -- credit notes
  original_id      uuid,                 -- credit notes: the invoice they correct
  invoice_type     text NOT NULL DEFAULT 'simplified' CHECK (invoice_type IN ('simplified', 'standard')), -- B2C | B2B
  issued_at        timestamptz NOT NULL DEFAULT now(),
  supply_date      date NOT NULL,
  currency         text NOT NULL,
  seller           jsonb NOT NULL,       -- snapshots: never change after issue
  buyer            jsonb NOT NULL,
  lines            jsonb NOT NULL,
  totals           jsonb NOT NULL,
  notes            text NOT NULL DEFAULT '',
  hash             text NOT NULL,        -- SHA-256 of the issued content (chained per store)
  previous_hash    text NOT NULL DEFAULT '',
  einvoice_status  text NOT NULL DEFAULT 'not_required'
                   CHECK (einvoice_status IN ('not_required', 'pending', 'submitted', 'accepted', 'rejected')),
  einvoice_ref     text NOT NULL DEFAULT '',
  created_by       text NOT NULL DEFAULT '',
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, number),
  UNIQUE (store_id, kind, sequence)
);
CREATE UNIQUE INDEX invoices_order_idx ON invoices (store_id, order_id) WHERE kind = 'invoice';
CREATE UNIQUE INDEX invoices_refund_idx ON invoices (store_id, refund_id) WHERE refund_id IS NOT NULL;
CREATE INDEX invoices_issued_idx ON invoices (store_id, issued_at DESC);
-- Issued invoices are immutable: only the e-invoicing status moves.
-- +goose StatementBegin
CREATE FUNCTION invoices_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF (NEW.number, NEW.sequence, NEW.seller, NEW.buyer, NEW.lines, NEW.totals, NEW.currency, NEW.issued_at, NEW.hash, NEW.notes)
     IS DISTINCT FROM (OLD.number, OLD.sequence, OLD.seller, OLD.buyer, OLD.lines, OLD.totals, OLD.currency, OLD.issued_at, OLD.hash, OLD.notes) THEN
    RAISE EXCEPTION 'issued invoices cannot be changed; issue a credit note';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER invoices_immutable BEFORE UPDATE ON invoices FOR EACH ROW EXECUTE FUNCTION invoices_immutable();

CREATE TABLE einvoice_submissions (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  invoice_id  uuid NOT NULL,
  provider    text NOT NULL,
  status      text NOT NULL CHECK (status IN ('submitted', 'accepted', 'rejected', 'error')),
  request     jsonb NOT NULL DEFAULT '{}',
  response    jsonb NOT NULL DEFAULT '{}',
  errors      jsonb NOT NULL DEFAULT '[]',
  attempts    integer NOT NULL DEFAULT 1,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX einvoice_submissions_invoice_idx ON einvoice_submissions (store_id, invoice_id, created_at);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['invoice_settings', 'invoice_series', 'invoices', 'einvoice_submissions']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd
REVOKE DELETE ON invoices FROM sooquna_app;

-- +goose Down
DROP TABLE einvoice_submissions;
DROP TABLE invoices;
DROP FUNCTION invoices_immutable();
DROP TABLE invoice_series;
DROP TABLE invoice_settings;
