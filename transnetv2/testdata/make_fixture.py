"""Make the fixture of transnetv2's tests and its torch reference.

    python -I -B make_fixture.py SEEDVR2X_CORE WEIGHTS

SEEDVR2X_CORE is the core/ folder of a seedvr2x checkout (its seedvr2x package holds the PyTorch
model, transnetv2/transnetv2_pytorch.py, and the detector, detector.py); WEIGHTS is
transnetv2.safetensors (the file next to this folder's parent, whose SHA-256 is checked). Needs
numpy, torch and safetensors.

Writes, next to this script:
  - fixture.rgb: FRAMES synthetic frames, 48x27 RGB24, 3,888 bytes each, in order. Nothing but
    gradients, boxes, noise, checkerboards and rings drawn here: no copyrighted content. Nine shots
    of four kinds, each kind moving, the first frame of each new shot at the frames of BOUNDARIES.
  - torch_reference.json: for each fixture length (the first 1, 2, 49, 50, 51, 99, 100, 101 and
    150 frames, and all of them), the probabilities of seedvr2x's Detector on those frames alone:
    its default batch of 4 windows a forward, on the CPU, float32, the weights given; each
    probability the shortest decimal text reading back as its float32, with the versions that made
    them.

It refuses (exit status 1) frames whose reference could not hold the tests' criteria: fewer than
three frames at 0.5 or more, or none under 0.3, in the full fixture; and, at any length, a
probability within 1e-6 of 0.3 (another engine's rounding could move it across the floor, and
change the runs the cuts come from) or a peak of a run at 0.3 or more within 1e-6 of a 4-decimal
rounding boundary (its score could round otherwise). Change SEED or the shots then.
"""

import hashlib
import json
import platform
import sys
from pathlib import Path

import numpy as np
import torch

HEIGHT, WIDTH = 27, 48
SEED = 2
SHOTS = [24, 26, 25, 25, 37, 43, 42, 38, 40]  # frames per shot
FRAMES = sum(SHOTS)
BOUNDARIES = list(np.cumsum(SHOTS)[:-1])
LENGTHS = [1, 2, 49, 50, 51, 99, 100, 101, 150, FRAMES]
WEIGHTS_SHA256 = "bb8c838811a5e52e23be70e2794646a758d2bf4dcbd110dec8211ae7b8cbefdf"
FLOOR = 0.3
MARGIN = 1e-6


def shot(kind: int, n: int, rng: np.random.Generator) -> np.ndarray:
    """n frames of a moving synthetic shot of the given kind (0 to 3), as uint8 (n, 27, 48, 3)."""
    y, x = np.mgrid[0:HEIGHT, 0:WIDTH].astype(np.float64)
    base = rng.uniform(0, 1, 3)
    vx, vy = rng.uniform(-1.5, 1.5, 2)
    texture = rng.uniform(0, 1, (HEIGHT, WIDTH * 3))
    out = np.empty((n, HEIGHT, WIDTH, 3), np.uint8)
    for t in range(n):
        if kind == 0:  # a diagonal gradient scrolling, a box drifting over it
            g = ((x + y * 0.5 + t * 2) % WIDTH) / WIDTH
            img = np.stack([g * base[0], g * base[1], (1 - g) * base[2]], -1)
            cx, cy = (10 + vx * t) % WIDTH, (8 + vy * t) % HEIGHT
            img[(abs(x - cx) < 6) & (abs(y - cy) < 4)] = 1 - base
        elif kind == 1:  # a noise texture panning
            off = int(t * 1.5) % (WIDTH * 2)
            v = texture[:, off : off + WIDTH]
            img = np.stack([v * base[0], v * base[1] * 0.6 + 0.2, v * base[2]], -1)
        elif kind == 2:  # a checkerboard sliding
            c = ((x + t) // 6 + y // 6) % 2
            img = np.stack([c * base[0] + (1 - c) * 0.1, c * 0.2 + (1 - c) * base[1], c * base[2]], -1)
        else:  # rings pulsing around a swaying centre
            r = np.hypot(x - 24 - 8 * np.sin(t / 7), y - 13)
            v = 0.5 + 0.5 * np.cos(r / 3 - t / 2)
            img = np.stack([v * base[0], v * base[1], v * base[2] * 0.5 + 0.3], -1)
        out[t] = np.clip(img * 255 + rng.normal(0, 3, img.shape), 0, 255).astype(np.uint8)
    return out


def detect(detector_class, weights: Path, frames: np.ndarray) -> np.ndarray:
    """seedvr2x's Detector on frames, its default batch, on the CPU: one float32 per frame."""
    with detector_class(weights, torch.device("cpu")) as detector:
        return np.concatenate([detector.push(frames), detector.finish()]).astype(np.float32)


def runs_peaks(p: np.ndarray) -> list[int]:
    """The peak of each run of frames at or above the floor (transnetv2.Cuts' runs: the float32
    widened exactly, the first of equal maxima), the last frame's included."""
    peaks, i = [], 0
    while i < len(p):
        if float(p[i]) < FLOOR:
            i += 1
            continue
        end = i
        while end < len(p) and float(p[end]) >= FLOOR:
            end += 1
        peaks.append(i + int(np.argmax(p[i:end])))
        i = end
    return peaks


def boundary_distance(v: float) -> float:
    """The distance from v to the nearest x.xxxx5, where a 4-decimal rounding changes."""
    return abs((v * 1e4) % 1 - 0.5) / 1e4


def refusals(p: np.ndarray, length: int) -> list[str]:
    found = []
    for i, v in enumerate(map(float, p)):
        if abs(v - FLOOR) <= MARGIN:
            found.append(f"length {length}, frame {i}: {v!r} within {MARGIN} of {FLOOR}")
    for i in runs_peaks(p):
        if boundary_distance(float(p[i])) <= MARGIN:
            found.append(f"length {length}, frame {i}: peak {float(p[i])!r} within {MARGIN} of a rounding boundary")
    return found


def main() -> int:
    core, weights = Path(sys.argv[1]), Path(sys.argv[2])
    digest = hashlib.sha256(weights.read_bytes()).hexdigest()
    if digest != WEIGHTS_SHA256:
        print(f"{weights}: SHA-256 {digest}, not {WEIGHTS_SHA256}", file=sys.stderr)
        return 1
    sys.path.insert(0, str(core))
    from seedvr2x.detector import BATCH, Detector  # noqa: PLC0415

    rng = np.random.default_rng(SEED)
    frames = np.concatenate([shot(i % 4, n, rng) for i, n in enumerate(SHOTS)])
    assert frames.shape == (FRAMES, HEIGHT, WIDTH, 3)
    references, problems = [], []
    for length in LENGTHS:
        p = detect(Detector, weights, frames[:length])
        assert p.shape == (length,)
        problems += refusals(p, length)
        references.append({
            "frames": length,
            "probabilities": [np.format_float_positional(v, unique=True, trim="-") for v in p],
        })
    full = detect(Detector, weights, frames)
    if (full >= 0.5).sum() < 3:
        problems.append(f"only {(full >= 0.5).sum()} frames at 0.5 or more")
    if not (full < FLOOR).any():
        problems.append(f"no frame under {FLOOR}")
    if problems:
        print("fixture refused:\n  " + "\n  ".join(problems), file=sys.stderr)
        return 1
    here = Path(__file__).resolve().parent
    raw = frames.tobytes()
    (here / "fixture.rgb").write_bytes(raw)
    reference = {
        "made_by": "make_fixture.py",
        "detector": "seedvr2x's Detector (core/seedvr2x/detector.py), batch %d, CPU, float32" % BATCH,
        "torch": torch.__version__,
        "torch_threads": torch.get_num_threads(),
        "numpy": np.__version__,
        "python": platform.python_version(),
        "machine": f"{platform.system()} {platform.machine()}",
        "weights_sha256": digest,
        "frames_sha256": hashlib.sha256(raw).hexdigest(),
        "shot_boundaries": [int(b) for b in BOUNDARIES],
        "lengths": references,
    }
    (here / "torch_reference.json").write_text(json.dumps(reference, indent=1) + "\n")
    strong = [(int(i), float(full[i])) for i in np.flatnonzero(full >= 0.5)]
    print(f"{FRAMES} frames written, frames at 0.5 or more: {strong}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
