#include <flutter/runtime_effect.glsl>

uniform vec2 uSize;
uniform sampler2D uTexture;
uniform float uTime;
uniform float uProgress;
uniform float uIntensity;

out vec4 fragColor;

float fieldAt(vec2 p, vec2 origin, float radius, float squash, float time, float swell, out vec2 n, out vec2 raw) {
  raw = p - origin;
  float mx = raw.x * squash;
  vec2 v = vec2(mx, raw.y);
  float l = max(length(v), 1.0);
  vec2 grad = vec2(v.x * squash, v.y) / l;
  float g = max(length(grad), 1e-3);

  float s = mx * 0.0058;
  float bend = 0.62 * sin(s + time * 1.1) + 0.38 * sin(s * 2.1 - time * 1.5 + 1.7);
  n = grad / g;
  return (l - radius) / g + swell * bend;
}

void main() {
  vec2 res = max(uSize, vec2(1.0, 1.0));
  vec2 p = FlutterFragCoord().xy;
  vec2 origin = vec2(res.x * 0.5, 0.0);

  float maxR = length(vec2(res.x * 0.65, res.y)) * 1.18;
  float radius = mix(-20.0, maxR, uProgress);
  float energy = sin(clamp(uProgress, 0.0, 1.0) * 3.14159265) * uIntensity;
  float swell = 18.0 * energy;
  float amplitude = 28.0;
  float width = 92.0;
  float aberration = 0.42;

  vec2 n;
  vec2 raw;
  float d = fieldAt(p, origin, radius, 0.68, uTime, swell, n, raw);

  float u = d / (width * (d > 0.0 ? 0.85 : 1.5));
  float lift = exp(-u * u);

  vec2 swollen = n * energy * amplitude * lift;
  vec2 samplePos = p - swollen;
  vec2 split = swollen * aberration;

  if (dot(split, split) < 0.0625) {
    vec2 uv = clamp(samplePos / res, vec2(0.001), vec2(0.999));
    fragColor = texture(uTexture, uv);
  } else {
    // 5-sample spectral chromatic aberration (from Libraries.dev DistortionWaveShaders)
    vec4 c0 = texture(uTexture, clamp((samplePos - split) / res, vec2(0.001), vec2(0.999)));
    vec4 c1 = texture(uTexture, clamp((samplePos - split * 0.5) / res, vec2(0.001), vec2(0.999)));
    vec4 c2 = texture(uTexture, clamp(samplePos / res, vec2(0.001), vec2(0.999)));
    vec4 c3 = texture(uTexture, clamp((samplePos + split * 0.5) / res, vec2(0.001), vec2(0.999)));
    vec4 c4 = texture(uTexture, clamp((samplePos + split) / res, vec2(0.001), vec2(0.999)));

    vec3 rgb = c0.rgb * vec3(0.571, 0.000, 0.000)
             + c1.rgb * vec3(0.343, 0.206, 0.000)
             + c2.rgb * vec3(0.086, 0.588, 0.086)
             + c3.rgb * vec3(0.000, 0.206, 0.343)
             + c4.rgb * vec3(0.000, 0.000, 0.571);
    float alpha = (c0.a + c1.a + c2.a + c3.a + c4.a) * 0.2;
    fragColor = vec4(rgb, alpha);
  }
}
