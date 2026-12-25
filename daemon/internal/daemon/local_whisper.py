#!/usr/bin/env python3
"""Warm local speech-to-text worker for agent-mesh (NDJSON over stdin/stdout).

Audio arrives base64-encoded on stdin and is decoded in memory via io.BytesIO + PyAV
(bundled with faster-whisper), so audio never touches disk.
"""

import argparse
import base64
import io
import json
import sys


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--model", required=True)
    ap.add_argument("--threads", type=int, default=2)
    ap.add_argument("--local-files-only", action="store_true")
    args = ap.parse_args()

    from faster_whisper import WhisperModel

    model = WhisperModel(
        args.model,
        device="cpu",
        compute_type="int8",
        cpu_threads=max(1, args.threads),
        local_files_only=args.local_files_only,
    )
    sys.stdout.write(json.dumps({"ready": True}) + "\n")
    sys.stdout.flush()

    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        req_id = ""
        try:
            req = json.loads(line)
            req_id = str(req.get("id", ""))
            raw = base64.b64decode(req["audio_b64"])
            lang = (req.get("language") or "").strip() or None
            prompt = (req.get("prompt") or "").strip() or None
            buf = io.BytesIO(raw)
            segments_iter, info = model.transcribe(
                buf,
                language=lang,
                initial_prompt=prompt,
                beam_size=1,
                vad_filter=True,
                vad_parameters={"min_silence_duration_ms": 500},
            )
            segments = []
            texts = []
            for seg in segments_iter:
                txt = seg.text.strip()
                segments.append(
                    {
                        "start": float(seg.start),
                        "end": float(seg.end),
                        "text": seg.text,
                        "no_speech_prob": float(getattr(seg, "no_speech_prob", 0.0) or 0.0),
                    }
                )
                if txt:
                    texts.append(txt)
            resp = {
                "id": req_id,
                "text": " ".join(texts),
                "language": getattr(info, "language", "") or "",
                "segments": segments,
            }
        except Exception as exc:
            resp = {"id": req_id, "error": str(exc)}
        sys.stdout.write(json.dumps(resp) + "\n")
        sys.stdout.flush()

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
