#!/usr/bin/env python3
"""Assertions for ci-topics-smoke-exapp.sh: reads files the CLI wrote; runs nothing itself.

Modes:
  listed   <models.json> <model id>   the model is listed and the runtime can run it
  ready    <models.json> <model id>   the model is installed and passed its probe
  embedded <passages.jsonl> <vectors.jsonl> <versions.json> <embed stdout>
"""
import json
import math
import sys

# Bits of the agenda and action items starters (cassini-annotations/startertopics).
AGENDA, ACTION_ITEMS = 1, 16
DIMENSIONS = 768
# A passage must be nearer to its own topic's definition than to the control
# by at least this much. Measured on amd64 and arm64: 0.09 for the opening
# and 0.13 for the commitment. A tokenizer, a prompt or a runtime that garbles
# the input closes the gap; the install probe bounds what a sound runtime can
# move it.
MIN_GAP = 0.03


def fail(message):
    sys.exit(f"[topics-smoke] FAIL {message}")


def model(path, model_id):
    with open(path, encoding="utf-8") as f:
        models = json.load(f)
    found = [m for m in models if m["id"] == model_id]
    if len(found) != 1 or found[0]["kind"] != "embedding":
        fail(f"{model_id} is not listed once as an embedding model: {found}")
    if found[0].get("runtime_supported") is not True:
        fail(f"this image's ONNX Runtime cannot run {model_id}: {found[0]}")
    return found[0]


def read_lines(path):
    with open(path, encoding="utf-8") as f:
        return [json.loads(line) for line in f if line.strip()]


def check_vector(name, vector):
    if len(vector) != DIMENSIONS or not all(math.isfinite(x) for x in vector):
        fail(f"{name}: not {DIMENSIONS} finite values")
    norm = math.sqrt(sum(x * x for x in vector))
    if abs(norm - 1) > 1e-3:
        fail(f"{name}: length {norm}, want 1")


def cosine(a, b):
    return sum(x * y for x, y in zip(a, b))


def embedded(passages_path, vectors_path, versions_path, stdout_path):
    header, *passages = read_lines(passages_path)
    texts_header, *texts = read_lines(vectors_path)
    with open(versions_path, encoding="utf-8") as f:
        versions = json.load(f)
    events = read_lines(stdout_path)

    if events != [{"locked": True}, {"count": len(passages)}]:
        fail(f"embed printed {events}; want locked, then the count")
    if header["format"] != "cassini.topic-passages.v1" or texts_header["format"] != "cassini.topic-text-vectors.v1":
        fail(f"formats {header['format']} and {texts_header['format']}")
    if header["count"] != len(passages) or len(passages) != 3 or header["dimensions"] != DIMENSIONS:
        fail(f"{len(passages)} passages under the header {header}")
    if not header["modelRevision"].startswith("embeddinggemma-2-text-int8@") or len(header["embedKey"]) != 64:
        fail(f"model revision or key: {header}")
    for key in ("modelRevision", "chunkerVersion", "recipeVersion", "detectorVersion"):
        if not versions[key] or versions[key] != header[key]:
            fail(f"topics versions says {key}={versions[key]!r}; the passages header says {header[key]!r}")
    for key in ("modelRevision", "chunkerVersion", "recipeVersion"):
        if texts_header[key] != header[key]:
            fail(f"embed-texts says {key}={texts_header[key]!r}; embed says {header[key]!r}")
    if header["language"] != "en" or header["languageConfidence"] < 0.6 or header["truncatedNone"] is not True:
        fail(f"language {header['language']} at {header['languageConfidence']}, truncatedNone {header['truncatedNone']}")

    for p in passages:
        check_vector(f"passage {p['ordinal']}", p["vector"])
        if not 0 < p["tokenCount"] <= 512 or p["wordCount"] <= 0:
            fail(f"passage {p['ordinal']}: {p['wordCount']} words, {p['tokenCount']} tokens")
    opening, commitment = passages[0], passages[1]
    if not opening.get("starterCues", 0) & AGENDA or not commitment.get("starterCues", 0) & ACTION_ITEMS:
        fail(f"starter cues {[p.get('starterCues', 0) for p in passages]}; want agenda on the first passage and action items on the second")

    by_id = {t["id"]: t["vector"] for t in texts}
    if sorted(by_id) != ["action-items", "agenda", "gardening"]:
        fail(f"embed-texts wrote {sorted(by_id)}")
    for name, vector in by_id.items():
        check_vector(name, vector)
    for passage, topic in ((opening, "agenda"), (commitment, "action-items")):
        own, control = cosine(passage["vector"], by_id[topic]), cosine(passage["vector"], by_id["gardening"])
        print(f"[topics-smoke]      passage {passage['ordinal']}: {topic} {own:.3f}, gardening {control:.3f}")
        if own - control < MIN_GAP:
            fail(f"passage {passage['ordinal']} is not nearer to {topic} ({own:.3f}) than to gardening ({control:.3f}) by {MIN_GAP}")
    print(f"[topics-smoke] OK   {len(passages)} passages and {len(texts)} definitions embedded with {header['modelRevision'][:40]}...")


def main():
    mode, args = sys.argv[1], sys.argv[2:]
    if mode == "listed":
        model(*args)
    elif mode == "ready":
        m = model(*args)
        if not m["installed"] or not m["ready"]:
            fail(f"{m['id']} is not installed and ready after the install: installed={m['installed']} ready={m['ready']}")
    elif mode == "embedded":
        embedded(*args)
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main()
