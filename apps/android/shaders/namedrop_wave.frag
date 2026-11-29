#include <flutter/runtime_effect.glsl>

uniform vec2 uSize;
uniform float uTime;
uniform float uProgress;
uniform float uIntensity;
uniform vec3 uPrimary;
uniform vec3 uAccent;

out vec4 fragColor;

float sq(float x) { return x * x; }

vec3 oklabToSRGB(vec3 c) {
  float l = c.x + 0.3963377774 * c.y + 0.2158037573 * c.z;
  float m = c.x - 0.1055613458 * c.y - 0.0638541728 * c.z;
  float s = c.x - 0.0894841775 * c.y - 1.2914855480 * c.z;
  l = l * l * l;
  m = m * m * m;
  s = s * s * s;
  vec3 lin = clamp(vec3(
    4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s,
    -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s,
    -0.0041960863 * l - 0.7034186147 * m + 1.7076147010 * s
  ), 0.0, 1.0);
  return mix(12.92 * lin, 1.055 * pow(lin, vec3(1.0 / 2.4)) - 0.055, step(vec3(0.0031308), lin));
}

float continuousRectSDF(vec2 p, vec2 halfSize, float radius) {
  float a = min(radius * 1.528665, min(halfSize.x, halfSize.y));
  vec2 q = abs(p) - (halfSize - a);
  if (q.x <= 0.0 || q.y <= 0.0) {
    return max(abs(p.x) - halfSize.x, abs(p.y) - halfSize.y);
  }
  const float n = 3.26;
  vec2 u = q / a;
  float norm = pow(pow(u.x, n) + pow(u.y, n), 1.0 / n);
  vec2 g = pow(u / max(norm, 1e-4), vec2(n - 1.0));
  return (norm - 1.0) * a / max(length(g), 1e-3);
}

vec3 paletteSample(int idx) {
  if (idx == 0) return vec3(0.74,  0.14,  0.09); // warm coral
  if (idx == 1) return vec3(0.82,  0.04,  0.15); // amber gold
  if (idx == 2) return vec3(0.76, -0.14,  0.04); // mint emerald
  if (idx == 3) return vec3(0.74, -0.09, -0.14); // electric cyan
  if (idx == 4) return vec3(0.66,  0.08, -0.20); // vivid indigo
  return vec3(0.70,  0.17, -0.08);               // magenta rose
}

vec3 paletteAt(float u) {
  float x = fract(u) * 6.0;
  int i = int(min(floor(x), 5.0));
  int j = (i + 1) - 6 * int(floor(float(i + 1) / 6.0));
  float m = fract(x);
  m = m * m * (3.0 - 2.0 * m);
  return mix(paletteSample(i), paletteSample(j), m);
}

void main() {
  vec2 res = max(uSize, vec2(1.0, 1.0));
  vec2 p = FlutterFragCoord().xy;
  vec2 origin = vec2(res.x * 0.5, 0.0);

  float maxR = length(vec2(res.x * 0.65, res.y)) * 1.18;
  float radius = mix(-20.0, maxR, uProgress);
  float clearRadius = mix(-140.0, maxR * 0.92, clamp((uProgress - 0.14) / 0.86, 0.0, 1.0));
  float hairClearRadius = mix(-220.0, maxR * 0.88, clamp((uProgress - 0.24) / 0.76, 0.0, 1.0));

  float energy = sin(clamp(uProgress, 0.0, 1.0) * 3.14159265) * uIntensity;
  float glow = smoothstep(0.0, 0.08, uProgress) * (1.0 - smoothstep(0.72, 1.0, uProgress)) * uIntensity;
  float rim = smoothstep(0.02, 0.16, uProgress) * (1.0 - smoothstep(0.82, 1.0, uProgress)) * uIntensity;

  // Bowed organic wave front
  vec2 raw = p - origin;
  float squash = 0.68;
  float mx = raw.x * squash;
  vec2 v = vec2(mx, raw.y);
  float l = max(length(v), 1.0);
  vec2 grad = vec2(v.x * squash, v.y) / l;
  float g = max(length(grad), 1e-3);
  float s = mx * 0.0058;
  float bend = 0.62 * sin(s + uTime * 1.1) + 0.38 * sin(s * 2.1 - uTime * 1.5 + 1.7);
  float d = (l - radius) / g + (18.0 * energy) * bend;

  vec2 c = p - res * 0.5;
  float cornerRadius = 38.0;
  float inset = max(-continuousRectSDF(c, res * 0.5, cornerRadius), 0.0);

  float lead = 64.0;
  float tail = 220.0;
  float along = raw.x * 0.0068;
  float lobes = 0.5 + 0.5 * sin(along * 1.3 + uTime * 1.4) * cos(along * 0.6 - uTime * 0.7 + 1.2);

  float bandA = 0.0;
  if (glow > 0.0 && d < lead) {
    if (d >= 0.0) {
      float k = 1.0 - d / lead;
      bandA = k * k * k * (k * (k * 6.0 - 15.0) + 10.0);
    } else {
      bandA = pow(1.0 - clamp(-d / (tail * mix(0.6, 1.3, lobes)), 0.0, 1.0), 2.3);
    }
    bandA *= glow * 0.78 * mix(0.55, 1.0, exp(-inset / 140.0));
  }

  float rimWidth = 18.0;
  float rimSoftness = 80.0;
  float around = atan(c.y / res.y, c.x / res.x);
  float shimmer = 0.5 + 0.5 * sin(uTime * 3.4 - around * 2.0);

  float rimA = 0.0;
  float hairA = 0.0;
  if (rim > 0.0 && inset < rimWidth * 3.2) {
    float hug = exp(-sq(inset / rimWidth));
    float reached = 1.0 - smoothstep(-lead * 0.7, lead * 0.5, d);
    float kept = smoothstep(-rimSoftness, rimSoftness, d + (radius - clearRadius) / g);
    rimA = hug * reached * kept * rim * (0.72 + 0.28 * shimmer) * 0.88;

    float line = 1.0 - smoothstep(1.2, 2.2, inset);
    float hairKept = smoothstep(-rimSoftness, rimSoftness, d + (radius - hairClearRadius) / g);
    hairA = line * reached * hairKept * rim * 0.72 * (0.55 + 0.45 * shimmer);
  }

  float a = 1.0 - (1.0 - bandA) * (1.0 - rimA);
  float total = 1.0 - (1.0 - a) * (1.0 - hairA);
  if (total <= 0.0005) {
    fragColor = vec4(0.0);
    return;
  }

  float flow = 0.62 + along * 0.2 + uTime * 0.13 + d * 0.0015 + 0.05 * sin(raw.y * 0.009 + uTime);
  vec3 lab = paletteAt(flow);
  vec3 warm = vec3(0.76, 0.14, 0.10);
  vec3 cool = vec3(0.70, -0.06, -0.18);
  lab = mix(lab, warm, 0.45 * exp(-sq((d - 30.0) / 50.0)));
  lab = mix(lab, cool, 0.45 * exp(-sq((d + 84.0) / 72.0)));
  lab.yz *= 1.22;
  lab = mix(lab, vec3(0.99, 0.0, 0.0), 0.62 * exp(-sq((d + 8.0) / 26.0)));

  vec3 srgb = oklabToSRGB(lab);
  srgb = mix(srgb, uPrimary, 0.12);
  srgb = mix(srgb, vec3(1.0), (hairA / max(total, 1e-4)) * 0.55);

  fragColor = vec4(srgb * total, total);
}
