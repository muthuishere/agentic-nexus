-- M2 run sources: the evidence passages a run's answer was measured against.
--
-- Until now the retrieved passages existed only on the live SSE `done` event, so
-- once the stream closed an `unsupported` verdict could not be inspected. The
-- verdict lives on the runs row; what it was measured against lives here.
--
-- `sources` is ONE opaque JSON envelope ({"sources":[{source,text,truncated}],
-- "dropped":N}), so the shape can grow without another migration. The writer
-- (Store.SaveRunSources) caps passage text and passage count before serialising,
-- so this column cannot become a document dump.
--
-- SECURITY: passages are document text. Nothing here is a credential, and the
-- credential-free conformance guard (caseNoCredentialColumns) still pins it.
CREATE TABLE IF NOT EXISTS run_sources (
	run_id     TEXT PRIMARY KEY,
	sources    TEXT NOT NULL,
	created_at TEXT NOT NULL
);
