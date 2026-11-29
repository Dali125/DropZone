import 'package:dropzone_app/ui/components/badge.dart';
// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:palm_ui/palm_ui.dart';

class PeerCard extends StatelessWidget {
  const PeerCard({
    super.key,
    required this.peer,
    required this.stagedCount,
    required this.onTap,
  });

  final Map<String, dynamic> peer;
  final int stagedCount;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = PalmUITheme.of(context);
    final os = (peer['os']?.toString() ?? 'unknown').toLowerCase();
    final type = (peer['device_type']?.toString() ?? 'unknown').toLowerCase();
    final sources =
        (peer['sources'] as List?)?.map((e) => e.toString()).toList() ?? const [];
    final endpoints = (peer['endpoints'] as List?) ?? const [];
    final state = peer['state']?.toString() ?? 'DISCOVERING';
    final fp = peer['fingerprint']?.toString() ?? '';
    final rssi = peer['ble_rssi'];

    final icon = switch (type) {
      'phone' => Icons.smartphone_rounded,
      'tablet' => Icons.tablet_android_rounded,
      'laptop' => Icons.laptop_rounded,
      _ => Icons.desktop_windows_rounded,
    };

    final stateColor = switch (state) {
      'CONNECTED' => theme.primary,
      'AVAILABLE' => theme.primary,
      _ => theme.mutedForeground,
    };

    final subtitleParts = <String>[
      os.toUpperCase(),
      if (fp.isNotEmpty) fp,
      if (endpoints.isNotEmpty)
        '${(endpoints.first as Map)['ip']}:${(endpoints.first as Map)['port']}',
      if (rssi != null) '$rssi dBm',
    ];

    return Padding(
      padding: const EdgeInsets.only(bottom: 10),
      child: PalmUICard(
        child: Material(
          type: MaterialType.transparency,
          child: InkWell(
            borderRadius: BorderRadius.circular(theme.radius - 2),
            onTap: onTap,
            child: Row(
              children: [
                Container(
                  width: 44,
                  height: 44,
                  decoration: BoxDecoration(
                    color: stateColor.withValues(alpha: 0.12),
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Icon(icon, color: stateColor),
                ),
                const SizedBox(width: 14),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      PalmUIText(
                        peer['name']?.toString() ?? 'DropZone Peer',
                        variant: PalmUITextVariant.h4,
                      ),
                      const SizedBox(height: 3),
                      Text(
                        subtitleParts.join(' • '),
                        style: TextStyle(
                          color: theme.mutedForeground,
                          fontSize: 12.5,
                        ),
                      ),
                      const SizedBox(height: 6),
                      Wrap(
                        spacing: 6,
                        children: [
                          AppBadge(label: state, color: stateColor),
                          for (final s in sources)
                            AppBadge(
                              label: s == 'MDNS' ? 'Wi-Fi' : 'BLE',
                              color: theme.mutedForeground,
                            ),
                        ],
                      ),
                    ],
                  ),
                ),
                const SizedBox(width: 8),
                PalmUIButton(
                  variant: PalmUIButtonVariant.secondary,
                  size: PalmUIButtonSize.sm,
                  onPressed: onTap,
                  child: Text(stagedCount > 0 ? 'Send ($stagedCount)' : 'Send'),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
