# Local passage retrieval

The trusted backend command `zirmeto search_passages` accepts one JSON request per line on stdin and returns one JSON array per request on stdout. Keep one worker per library to reuse its private in-memory FTS5 index and signed 256-byte passage vectors. EOF releases the cache. Use the same model-store root as transcription (`--cache-root`).

The backend adapter must resolve its caller's current readable recordings before every request. It supplies the complete `visible` object mapping catalog IDs to trusted local copies of the corresponding published Opus or transcription files. Keep this object on the server side. Web and assistant clients supply the query and optional filters only.

```json
{"query":"travel costs","speaker":{"recording_id":"meeting-42","id":"spk_host"},"date_from":"2026-12-01","date_to":"2026-12-09","limit":5,"visible":{"meeting-42":"/private/archive/meeting-42.opus"}}
```

A hit includes the catalog `recording_id`, passage `ordinal`, source `speaker`, current `resolved_speaker`, `turns`, flat word `positions`, passage `text`, `start` and `end` in milliseconds, and the fused `score`. An optional `recording_id` filter intersects the other filters. A missing limit returns the full ranked union.

Install the catalog's `embeddinggemma-2-text-int8` model through Zirmeto Settings or the existing model CLI. Cold searches return full-text matches immediately while the worker builds passage vectors in the background. Later requests use hybrid retrieval once the build finishes. Search also uses full-text retrieval while inference is unavailable. Before tokenizer installation the lexical chunker uses a conservative UTF-8 byte budget. Installing the tokenizer replaces these provisional passages. Each request reads the current source and speaker metadata. Removing a recording from the supplied snapshot evicts its rows and vectors.

The offline conformance suite reads the unmodified D119 cases pinned in `vectors_test.go`. To also exercise local inference, point `CASSINI_TOPICS_MODEL_DIR` at the decompressed catalog files and `CASSINI_LIB_DIR` at the ONNX Runtime library directory.
