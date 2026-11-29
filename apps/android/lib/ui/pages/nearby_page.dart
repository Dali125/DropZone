import 'package:dropzone_app/ui/components/nearby_radar_card.dart';
import 'package:dropzone_app/ui/components/peer_card.dart';
// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:palm_ui/palm_ui.dart';

class NearbyPage extends StatelessWidget {
  const NearbyPage({
    super.key,
    required this.selfInfo,
    required this.discovering,
    required this.hasPermissions,
    required this.devices,
    required this.stagedFiles,
    required this.stagedFolder,
    required this.statusText,
    required this.pulseController,
    required this.onPickFiles,
    required this.onPickFolder,
    required this.onClearStaged,
    required this.onRequestPermissions,
    required this.onSendToPeer,
    required this.onToggleDiscovery,
  });

  final Map<String, dynamic> selfInfo;
  final bool discovering;
  final bool hasPermissions;
  final List<Map<String, dynamic>> devices;
  final List<Map<String, String>> stagedFiles;
  final Map<String, String>? stagedFolder;
  final String statusText;
  final AnimationController pulseController;
  final VoidCallback onPickFiles;
  final VoidCallback onPickFolder;
  final VoidCallback onClearStaged;
  final VoidCallback onRequestPermissions;
  final ValueChanged<Map<String, dynamic>> onSendToPeer;
  final VoidCallback onToggleDiscovery;

  @override
  Widget build(BuildContext context) {
    final theme = PalmUITheme.of(context);
    final stagedCount = stagedFiles.length + (stagedFolder != null ? 1 : 0);

    return ListView(
      padding: const EdgeInsets.fromLTRB(16, 4, 16, 24),
      children: [
        PalmUICard(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  Expanded(
                    child: PalmUIButton(
                      onPressed: onPickFiles,
                      child: const Row(
                        mainAxisAlignment: MainAxisAlignment.center,
                        children: [
                          Icon(Icons.upload_file_rounded, size: 18),
                          SizedBox(width: 8),
                          Text('Select Files'),
                        ],
                      ),
                    ),
                  ),
                  const SizedBox(width: 10),
                  Expanded(
                    child: PalmUIButton(
                      variant: PalmUIButtonVariant.outline,
                      onPressed: onPickFolder,
                      child: const Row(
                        mainAxisAlignment: MainAxisAlignment.center,
                        children: [
                          Icon(Icons.folder_open_rounded, size: 18),
                          SizedBox(width: 8),
                          Text('Select Folder'),
                        ],
                      ),
                    ),
                  ),
                ],
              ),
              if (stagedCount > 0) ...[
                const SizedBox(height: 10),
                Row(
                  children: [
                    Expanded(
                      child: Text(
                        'Ready to send: ${stagedFiles.length} file(s)${stagedFolder != null ? ' + folder "${stagedFolder!['name']}"' : ''}',
                        style: TextStyle(
                          color: theme.cardForeground,
                          fontSize: 13,
                        ),
                      ),
                    ),
                    PalmUIButton(
                      variant: PalmUIButtonVariant.ghost,
                      size: PalmUIButtonSize.sm,
                      onPressed: onClearStaged,
                      child: const Text('Clear'),
                    ),
                  ],
                ),
              ],
            ],
          ),
        ),
        if (!hasPermissions) ...[
          const SizedBox(height: 12),
          PalmUICard(
            child: Row(
              children: [
                Icon(Icons.bluetooth_searching_rounded, color: theme.primary),
                const SizedBox(width: 12),
                const Expanded(
                  child: PalmUIText(
                    'Allow Bluetooth, Nearby Wi-Fi & Notifications permissions.',
                  ),
                ),
                const SizedBox(width: 8),
                PalmUIButton(
                  size: PalmUIButtonSize.sm,
                  onPressed: onRequestPermissions,
                  child: const Text('Allow'),
                ),
              ],
            ),
          ),
        ],
        const SizedBox(height: 14),
        Row(
          children: [
            const PalmUIText(
              'Nearby Devices',
              variant: PalmUITextVariant.h4,
            ),
            const Spacer(),
            PalmUIBadge(
              variant: PalmUIBadgeVariant.secondary,
              child: Text('${devices.length} found'),
            ),
          ],
        ),
        const SizedBox(height: 8),
        NearbyRadarCard(
          scanning: discovering,
          controller: pulseController,
          devices: devices,
          stagedCount: stagedCount,
          onSelectDevice: onSendToPeer,
        ),
        const SizedBox(height: 10),
        if (devices.isEmpty)
          PalmUICard(
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 20),
              child: Column(
                mainAxisAlignment: MainAxisAlignment.center,
                crossAxisAlignment: CrossAxisAlignment.center,
                children: [
                  Icon(
                    Icons.devices_rounded,
                    size: 36,
                    color: theme.mutedForeground,
                  ),
                  const SizedBox(height: 10),
                  Text(
                    discovering
                        ? 'Listening for nearby DropZone devices'
                        : 'Discovery paused',
                    style: TextStyle(
                      color: theme.cardForeground,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                  const SizedBox(height: 6),
                  Text(
                    statusText,
                    style: TextStyle(
                      color: theme.mutedForeground,
                      fontSize: 13,
                    ),
                    textAlign: TextAlign.center,
                  ),
                ],
              ),
            ),
          )
        else
          ...devices.map(
            (peer) => PeerCard(
              peer: peer,
              stagedCount: stagedCount,
              onTap: () => onSendToPeer(peer),
            ),
          ),
      ],
    );
  }
}
