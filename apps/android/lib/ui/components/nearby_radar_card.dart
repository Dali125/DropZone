import 'dart:math' as math;
import 'dart:ui' as ui;

// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:palm_ui/palm_ui.dart';

class NearbyRadarCard extends StatelessWidget {
  const NearbyRadarCard({
    super.key,
    required this.scanning,
    required this.controller,
    required this.devices,
    required this.stagedCount,
    required this.onSelectDevice,
  });

  final bool scanning;
  final AnimationController controller;
  final List<Map<String, dynamic>> devices;
  final int stagedCount;
  final ValueChanged<Map<String, dynamic>> onSelectDevice;

  @override
  Widget build(BuildContext context) {
    final theme = PalmUITheme.of(context);
    const radarHeight = 228.0;

    return PalmUICard(
      child: SizedBox(
        width: double.infinity,
        height: radarHeight,
        child: LayoutBuilder(
          builder: (context, constraints) {
            final w = constraints.maxWidth;
            final h = constraints.maxHeight;
            final cx = w / 2;
            final cy = h / 2;
            final maxR = math.min(w, h) * 0.41;
            final positions = _computePeerPositions(devices, cx, cy, maxR, w, h);

            return Stack(
              alignment: Alignment.center,
              children: [
                Positioned.fill(
                  child: AnimatedBuilder(
                    animation: controller,
                    builder: (context, _) => CustomPaint(
                      painter: RadarFieldPainter(
                        progress: scanning ? controller.value : 0.0,
                        active: scanning,
                        primary: theme.primary,
                        border: theme.border,
                      ),
                    ),
                  ),
                ),
                // Center self-device hub
                Container(
                  width: 44,
                  height: 44,
                  decoration: BoxDecoration(
                    color: theme.primary.withValues(alpha: 0.14),
                    shape: BoxShape.circle,
                    border: Border.all(color: theme.primary, width: 1.8),
                    boxShadow: [
                      BoxShadow(
                        color: theme.primary.withValues(alpha: 0.22),
                        blurRadius: 12,
                      ),
                    ],
                  ),
                  child: Icon(
                    Icons.smartphone_rounded,
                    color: theme.primary,
                    size: 20,
                  ),
                ),
                // Discovered peer nodes
                for (var i = 0; i < devices.length; i++)
                  _RadarPeerNode(
                    device: devices[i],
                    position: positions[i],
                    onTap: () => onSelectDevice(devices[i]),
                  ),
                // Top-left live status pill
                Positioned(
                  left: 0,
                  top: 0,
                  child: Container(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 10,
                      vertical: 4,
                    ),
                    decoration: BoxDecoration(
                      color: theme.secondary.withValues(alpha: 0.85),
                      borderRadius: BorderRadius.circular(999),
                      border: Border.all(color: theme.border),
                    ),
                    child: Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        AnimatedBuilder(
                          animation: controller,
                          builder: (context, _) {
                            final pulse = scanning
                                ? 0.45 + 0.55 * math.sin(controller.value * math.pi * 2).abs()
                                : 1.0;
                            return Container(
                              width: 7,
                              height: 7,
                              decoration: BoxDecoration(
                                shape: BoxShape.circle,
                                color: (scanning
                                        ? theme.primary
                                        : theme.mutedForeground)
                                    .withValues(alpha: pulse),
                              ),
                            );
                          },
                        ),
                        const SizedBox(width: 6),
                        Text(
                          scanning ? 'SCANNING' : 'PAUSED',
                          style: TextStyle(
                            color: theme.secondaryForeground,
                            fontSize: 10,
                            fontWeight: FontWeight.w700,
                            letterSpacing: 0.8,
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
                // Bottom hint
                Positioned(
                  left: 0,
                  right: 0,
                  bottom: 0,
                  child: Center(
                    child: Text(
                      scanning
                          ? (devices.isEmpty
                              ? 'Bring a phone close for NameDrop'
                              : 'Tap a peer to send${stagedCount > 0 ? ' ($stagedCount)' : ''}')
                          : 'Radar paused',
                      style: TextStyle(
                        color: theme.mutedForeground,
                        fontSize: 11.5,
                      ),
                    ),
                  ),
                ),
              ],
            );
          },
        ),
      ),
    );
  }

  List<Offset> _computePeerPositions(
    List<Map<String, dynamic>> items,
    double cx,
    double cy,
    double maxR,
    double width,
    double height,
  ) {
    final result = <Offset>[];
    final usedAngles = <double>[];
    const minAngleGap = 0.55; // ~31 degrees separation

    for (var i = 0; i < items.length; i++) {
      final dev = items[i];
      final id = dev['device_id']?.toString() ?? '$i';
      final rssi = (dev['ble_rssi'] as num?)?.toDouble();
      final normDist = rssi != null
          ? ((-rssi - 38.0) / 52.0).clamp(0.38, 0.90)
          : 0.68;

      var angle = ((id.hashCode & 0xFFFF) / 65535.0) * math.pi * 2.0;
      var attempts = 0;
      while (usedAngles.any((a) => _angleDiff(a, angle) < minAngleGap) &&
          attempts < 12) {
        angle = (angle + minAngleGap) % (math.pi * 2.0);
        attempts++;
      }
      usedAngles.add(angle);

      final px = (cx + math.cos(angle) * maxR * normDist)
          .clamp(38.0, math.max(38.0, width - 38.0))
          .toDouble();
      final py = (cy + math.sin(angle) * maxR * normDist)
          .clamp(28.0, math.max(28.0, height - 36.0))
          .toDouble();
      result.add(Offset(px, py));
    }
    return result;
  }

  static double _angleDiff(double a, double b) {
    final d = (a - b).abs() % (math.pi * 2.0);
    return d > math.pi ? (math.pi * 2.0 - d) : d;
  }
}

class _RadarPeerNode extends StatelessWidget {
  const _RadarPeerNode({
    required this.device,
    required this.position,
    required this.onTap,
  });

  final Map<String, dynamic> device;
  final Offset position;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = PalmUITheme.of(context);
    final name = device['name']?.toString() ?? 'Peer';
    final devType = (device['device_type']?.toString() ?? '').toLowerCase();
    final state = device['state']?.toString() ?? 'DISCOVERING';
    final isReady = state == 'CONNECTED' || state == 'AVAILABLE';
    final ringColor = isReady ? theme.primary : theme.mutedForeground;

    final icon = switch (devType) {
      'phone' => Icons.smartphone_rounded,
      'tablet' => Icons.tablet_android_rounded,
      'laptop' => Icons.laptop_rounded,
      _ => Icons.desktop_windows_rounded,
    };

    return Positioned(
      left: position.dx - 38,
      top: position.dy - 24,
      width: 76,
      child: Material(
        type: MaterialType.transparency,
        child: InkWell(
          borderRadius: BorderRadius.circular(18),
          onTap: onTap,
          child: Padding(
            padding: const EdgeInsets.symmetric(vertical: 2),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                Container(
                  width: 36,
                  height: 36,
                  decoration: BoxDecoration(
                    color: theme.card,
                    shape: BoxShape.circle,
                    border: Border.all(color: ringColor, width: 1.8),
                    boxShadow: [
                      BoxShadow(
                        color: ringColor.withValues(alpha: 0.24),
                        blurRadius: 10,
                      ),
                    ],
                  ),
                  child: Icon(icon, size: 17, color: theme.cardForeground),
                ),
                const SizedBox(height: 3),
                Container(
                  padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
                  decoration: BoxDecoration(
                    color: theme.card.withValues(alpha: 0.92),
                    borderRadius: BorderRadius.circular(999),
                    border: Border.all(color: theme.border, width: 0.8),
                  ),
                  child: Text(
                    name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    textAlign: TextAlign.center,
                    style: TextStyle(
                      color: theme.cardForeground,
                      fontSize: 10,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class RadarFieldPainter extends CustomPainter {
  RadarFieldPainter({
    required this.progress,
    required this.active,
    required this.primary,
    required this.border,
  });

  final double progress;
  final bool active;
  final Color primary;
  final Color border;

  @override
  void paint(Canvas canvas, Size size) {
    final center = Offset(size.width / 2, size.height / 2);
    final maxR = math.min(size.width, size.height) * 0.41;

    // Subtle radial ambient glow
    final bgGlow = Paint()
      ..shader = ui.Gradient.radial(
        center,
        maxR,
        [
          primary.withValues(alpha: active ? 0.10 : 0.04),
          primary.withValues(alpha: 0.0),
        ],
      );
    canvas.drawCircle(center, maxR, bgGlow);

    // Orthogonal crosshairs
    final axisPaint = Paint()
      ..strokeWidth = 0.8
      ..color = border.withValues(alpha: 0.45);
    canvas.drawLine(
      Offset(center.dx - maxR, center.dy),
      Offset(center.dx + maxR, center.dy),
      axisPaint,
    );
    canvas.drawLine(
      Offset(center.dx, center.dy - maxR),
      Offset(center.dx, center.dy + maxR),
      axisPaint,
    );

    // Concentric range rings
    for (final factor in const [0.28, 0.54, 0.78, 1.0]) {
      final ringPaint = Paint()
        ..style = PaintingStyle.stroke
        ..strokeWidth = factor == 1.0 ? 1.2 : 0.9
        ..color = (factor == 1.0 ? primary : border)
            .withValues(alpha: factor == 1.0 ? 0.28 : 0.55);
      canvas.drawCircle(center, maxR * factor, ringPaint);
    }

    // Perimeter degree ticks
    const tickCount = 24;
    for (var i = 0; i < tickCount; i++) {
      final a = (i / tickCount) * math.pi * 2.0;
      final isCardinal = i % 6 == 0;
      final inner = maxR - (isCardinal ? 6.0 : 3.5);
      final tickPaint = Paint()
        ..strokeWidth = isCardinal ? 1.3 : 0.8
        ..color = primary.withValues(alpha: isCardinal ? 0.38 : 0.18);
      canvas.drawLine(
        Offset(center.dx + math.cos(a) * inner, center.dy + math.sin(a) * inner),
        Offset(center.dx + math.cos(a) * maxR, center.dy + math.sin(a) * maxR),
        tickPaint,
      );
    }

    if (!active) return;

    // Rotating sweep cone
    final angle = progress * math.pi * 2.0;
    final sweepPaint = Paint()
      ..shader = ui.Gradient.sweep(
        center,
        [
          primary.withValues(alpha: 0.0),
          primary.withValues(alpha: 0.24),
          primary.withValues(alpha: 0.02),
        ],
        const [0.0, 0.18, 0.22],
        TileMode.clamp,
        0.0,
        math.pi * 2.0,
        Matrix4.rotationZ(angle).storage,
      );
    canvas.drawCircle(center, maxR, sweepPaint);

    // Leading sweep beam
    final beamAngle = angle + (0.18 * math.pi * 2.0);
    final beamPaint = Paint()
      ..strokeWidth = 1.5
      ..strokeCap = StrokeCap.round
      ..shader = ui.Gradient.linear(
        center,
        Offset(
          center.dx + math.cos(beamAngle) * maxR,
          center.dy + math.sin(beamAngle) * maxR,
        ),
        [
          primary.withValues(alpha: 0.05),
          primary.withValues(alpha: 0.65),
        ],
      );
    canvas.drawLine(
      center,
      Offset(
        center.dx + math.cos(beamAngle) * maxR,
        center.dy + math.sin(beamAngle) * maxR,
      ),
      beamPaint,
    );

    // Dual staggered expanding pulse rings
    for (final offset in const [0.0, 0.5]) {
      final t = (progress + offset) % 1.0;
      final eased = Curves.easeOut.transform(t);
      final pulseR = maxR * (0.12 + 0.88 * eased);
      final pulsePaint = Paint()
        ..style = PaintingStyle.stroke
        ..strokeWidth = 1.4
        ..color = primary.withValues(alpha: (1.0 - eased) * 0.34);
      canvas.drawCircle(center, pulseR, pulsePaint);
    }
  }

  @override
  bool shouldRepaint(covariant RadarFieldPainter oldDelegate) =>
      oldDelegate.progress != progress ||
      oldDelegate.active != active ||
      oldDelegate.primary != primary ||
      oldDelegate.border != border;
}
