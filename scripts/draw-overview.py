#!/usr/bin/env python3
"""
Draws docs/images/overview.svg, the picture of the home page and the README: two curves of the example, combined by a
`function` curve (maximum), and the RPM curve that the fan analysis measured for the fan, with the range the curve value
is scaled to (minPwm..maxPwm, maxPwmRule: saturation) and where it lands.

    scripts/draw-overview.py > docs/images/overview.svg

The numbers follow the code: a linear curve between min and max, the maximum of the curves, the scaling of
internal/controller/controller.go ([1..255] to [minPwm..maxPwm]) and the saturation point of the fan analysis (the
lowest PWM value with 98 % of the peak RPM). The measured fan is a model of a typical fan, not a recording.
"""

import math

# --- the numbers --------------------------------------------------------------------------------------------------

CURVES = [  # id, sensor, its temperature, min, max (°C)
    ("cpu_curve", "cpu_package", 62, 40, 80),
    ("gpu_curve", "gpu", 58, 50, 90),
]
START_PWM, MIN_PWM, PEAK_RPM_START = 60, 48, 560  # the fan starts at PWM 60, keeps spinning down to 48


def linear(temperature: float, low: float, high: float) -> float:
    """The value of a linear curve, 0..255."""
    return max(0.0, min(255.0, (temperature - low) / (high - low) * 255))


def rpm(pwm: float) -> float:
    """The measured RPM curve of the model fan: stopped below its start PWM, then rising until it saturates."""
    if pwm < START_PWM:
        return 0.0
    return PEAK_RPM_START + 1440 * (1 - math.exp(-(pwm - START_PWM) / 37.4))


values = {curve_id: linear(t, low, high) for curve_id, _, t, low, high in CURVES}
value = max(values.values())
peak = rpm(255)
saturation = next(p for p in range(256) if rpm(p) >= 0.98 * peak)
max_pwm = saturation
target = MIN_PWM + round(((value - 1) / 254) * (max_pwm - MIN_PWM))
target_rpm = rpm(target)


def percent(v: float) -> int:
    return round(v / 255 * 100)


# --- the drawing --------------------------------------------------------------------------------------------------

W, H = 1000, 310
TOP, BOTTOM = 52, 250  # plot area, y
L0, L1 = 80, 420  # left plot, x: 30..90 °C
R0, R1 = 640, 970  # right plot, x: 0..255 PWM
T0, T1 = 30, 90
RPM_MAX = 2200


def f(v: float) -> str:
    return f"{v:.1f}".rstrip("0").rstrip(".")


def lx(t: float) -> float:
    return L0 + (t - T0) * (L1 - L0) / (T1 - T0)


def ly(v: float) -> float:  # 0..255
    return BOTTOM - v / 255 * (BOTTOM - TOP)


def rx(p: float) -> float:
    return R0 + p / 255 * (R1 - R0)


def ry(r: float) -> float:
    return BOTTOM - r / RPM_MAX * (BOTTOM - TOP)


out: list[str] = []
add = out.append

add(f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" width="{W}" height="{H}" role="img"
     aria-label="Two curves, combined by their maximum, give {percent(value)} %. fan2go scales that to the range it measured for the fan, PWM {MIN_PWM} to {max_pwm}: PWM {target}, {round(target_rpm, -1):.0f} RPM.">
  <!-- drawn by scripts/draw-overview.py: change the numbers there, not here -->
  <style>
    :root {{ --fan: #3b6182; --sensor: #7a5c00; --curve: #a9441c; --fg: #2a323d; --muted: #556070; --grid: #d3dbe4; --band: #3b618222; }}
    @media (prefers-color-scheme: dark) {{
      :root {{ --fan: #8eaecb; --sensor: #e3bc4a; --curve: #e8835a; --fg: #c9d1dc; --muted: #a7b1bf; --grid: #303844; --band: #8eaecb26; }}
    }}
    text {{ font-family: "Inter", system-ui, -apple-system, "Segoe UI", sans-serif; font-size: 15px; fill: var(--muted); font-variant-numeric: tabular-nums; }}
    .head {{ font-size: 17px; font-weight: 600; fill: var(--fg); }}
    .title {{ font-size: 16px; fill: var(--fg); }}
    .code {{ font-family: ui-monospace, "JetBrains Mono", "Roboto Mono", monospace; }}
    .grid {{ stroke: var(--grid); stroke-width: 1; fill: none; }}
    .axis {{ stroke: var(--muted); stroke-width: 1.5; fill: none; }}
    .guide {{ stroke: var(--fg); stroke-width: 1; stroke-dasharray: 4 3; fill: none; opacity: 0.7; }}
  </style>''')

# left: the curves
add(f'  <text x="{L0}" y="24"><tspan class="head">Curves</tspan><tspan dx="10">combined with</tspan>'
    ' <tspan class="code" style="fill: var(--curve)">function: maximum</tspan></text>')
grid = [f"M{f(lx(t))} {TOP} V{BOTTOM}" for t in range(T0, T1 + 1, 10)]
grid += [f"M{L0} {f(ly(v))} H{L1}" for v in (0, 63.75, 127.5, 191.25, 255)]
add(f'  <path class="grid" d="{" ".join(grid)}"/>')
add(f'  <path class="axis" d="M{L0} {TOP - 6} V{BOTTOM} H{L1 + 6}"/>')
for t in range(T0, T1 + 1, 10):
    add(f'  <text x="{f(lx(t))}" y="{BOTTOM + 17}" text-anchor="middle">{t}</text>')
for p in (0, 25, 50, 75, 100):
    add(f'  <text x="{L0 - 8}" y="{f(ly(p * 2.55) + 4)}" text-anchor="end">{p}</text>')
add(f'  <text class="title" x="{f((L0 + L1) / 2)}" y="{BOTTOM + 40}" text-anchor="middle">temperature (°C)</text>')
add(f'  <text class="title" transform="translate({L0 - 40} {f((TOP + BOTTOM) / 2)}) rotate(-90)" text-anchor="middle">curve value (%)</text>')

winner = max(values, key=values.get)
for curve_id, sensor, t, low, high in CURVES:
    wins = curve_id == winner
    d = f"M{L0} {BOTTOM} H{f(lx(low))} L{f(lx(high))} {TOP}" + (f" H{L1}" if high < T1 else "")
    dash = "" if wins else "; stroke-dasharray: 6 4; opacity: 0.75"
    add(f'  <path d="{d}" style="stroke: var(--curve); stroke-width: {3 if wins else 2}; fill: none; stroke-linejoin: round{dash}"/>')
    px, py = lx(t), ly(values[curve_id])
    add(f'  <circle cx="{f(px)}" cy="{f(py)}" r="{5 if wins else 4}" style="fill: var(--curve){"" if wins else "; opacity: 0.75"}"/>')
    # the label of the curve and the reading of its sensor, in two lines: the one that wins in the free top left
    # corner, above its result, the other right of its point
    tx_, anchor = (L0 + 8, "start") if wins else (px + 10, "start")
    ty_ = TOP + 16 if wins else py + 4
    add(f'  <text class="code" x="{f(tx_)}" y="{f(ty_)}" text-anchor="{anchor}" style="fill: var(--curve)">{curve_id}</text>')
    add(f'  <text x="{f(tx_)}" y="{f(ty_ + 15)}" text-anchor="{anchor}"><tspan class="code" style="fill: var(--sensor)">{sensor}</tspan>'
        f' {t} °C → {percent(values[curve_id])} %</text>')
# the result of the maximum on the value axis
add(f'  <path class="guide" d="M{f(lx(CURVES[0][2]))} {f(ly(value))} H{L0}"/>')
add(f'  <text x="{L0 + 6}" y="{f(ly(value) - 7)}" style="fill: var(--curve); font-weight: 600">maximum: {percent(value)} %</text>')

# the step between the two
mid = (L1 + R0 - 50) / 2
add(f'  <path d="M{L1 + 26} 150 H{R0 - 76}" style="stroke: var(--muted); stroke-width: 1.5; fill: none"/>')
add(f'  <path d="M{R0 - 66} 150 l-11 -6 v12 z" style="fill: var(--muted)"/>')
add(f'  <text x="{f(mid)}" y="140" text-anchor="middle">scaled to</text>')
add(f'  <text x="{f(mid)}" y="170" text-anchor="middle" class="code">{MIN_PWM}..{max_pwm}</text>')

# right: the measured fan
add(f'  <text x="{R0}" y="24"><tspan class="head">Fan</tspan><tspan dx="10">its RPM curve, measured by the fan analysis</tspan></text>')
grid = [f"M{f(rx(p))} {TOP} V{BOTTOM}" for p in range(0, 256, 64)] + [f"M{f(rx(255))} {TOP} V{BOTTOM}"]
grid += [f"M{R0} {f(ry(r))} H{R1}" for r in range(0, RPM_MAX + 1, 500)]
add(f'  <path class="grid" d="{" ".join(grid)}"/>')
# the range the curve value is scaled to
add(f'  <rect x="{f(rx(MIN_PWM))}" y="{TOP}" width="{f(rx(max_pwm) - rx(MIN_PWM))}" height="{BOTTOM - TOP}" style="fill: var(--band)"/>')
add(f'  <path class="axis" d="M{R0} {TOP - 6} V{BOTTOM} H{R1 + 6}"/>')
for p in (0, 64, 128, 192, 255):
    add(f'  <text x="{f(rx(p))}" y="{BOTTOM + 17}" text-anchor="middle">{p}</text>')
for r in range(0, RPM_MAX + 1, 500):
    add(f'  <text x="{R0 - 8}" y="{f(ry(r) + 4)}" text-anchor="end">{r}</text>')
add(f'  <text class="title" x="{f((R0 + R1) / 2)}" y="{BOTTOM + 40}" text-anchor="middle">PWM</text>')
add(f'  <text class="title" transform="translate({R0 - 48} {f((TOP + BOTTOM) / 2)}) rotate(-90)" text-anchor="middle">RPM</text>')
points = [(p, rpm(p)) for p in range(START_PWM, 256)]
d = f"M{R0} {f(ry(0))} H{f(rx(START_PWM))} " + " ".join(f"L{f(rx(p))} {f(ry(r))}" for p, r in points)
add(f'  <path d="{d}" style="stroke: var(--fan); stroke-width: 3; fill: none; stroke-linejoin: round"/>')
# the marks of the analysis
for p, label, dy in ((MIN_PWM, "minPwm", 0), (START_PWM, "startPwm", 13), (saturation, "saturation", 0)):
    add(f'  <path d="M{f(rx(p))} {BOTTOM} v-8" style="stroke: var(--fan); stroke-width: 2"/>')
# minPwm and startPwm are close: one label for both, right of their ticks
add(f'  <text class="code" x="{f(rx(START_PWM) + 6)}" y="{BOTTOM - 12}" style="fill: var(--fan); font-size: 14px">'
    f'minPwm {MIN_PWM} · startPwm {START_PWM}</text>')
add(f'  <circle cx="{f(rx(saturation))}" cy="{f(ry(rpm(saturation)))}" r="4" style="fill: none; stroke: var(--fan); stroke-width: 2"/>')
add(f'  <text class="code" x="{f(rx(saturation))}" y="{f(ry(rpm(saturation)) - 12)}" text-anchor="middle" style="fill: var(--fan); font-size: 14px">saturation {saturation}</text>')
# where the curve value lands
tx, ty = rx(target), ry(target_rpm)
add(f'  <path class="guide" d="M{f(tx)} {BOTTOM} V{f(ty)} H{R0}"/>')
add(f'  <circle cx="{f(tx)}" cy="{f(ty)}" r="5" style="fill: var(--curve)"/>')
add(f'  <text x="{f(tx + 8)}" y="{f(ty + 18)}" style="fill: var(--fg); font-weight: 600">PWM {target}, {round(target_rpm, -1):.0f} RPM</text>')

add("</svg>")
print("\n".join(out))
