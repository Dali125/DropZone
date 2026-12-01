import 'dart:async';
import 'dart:math' as math;
import 'dart:ui' as ui;
import 'package:dropzone_app/ui/pages/nearby_page.dart';
import 'package:dropzone_app/ui/theme/app_themes.dart';
// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:palm_ui/dynamic_color.dart';
import 'package:palm_ui/palm_ui.dart';

void main() {
  runApp(const DropZoneApp());
}

class DropZoneApp extends StatefulWidget {
  const DropZoneApp({super.key});

  @override
  State<DropZoneApp> createState() => _DropZoneAppState();
}

class _DropZoneAppState extends State<DropZoneApp> {
  PalmUIDynamicThemes _dynamic = const PalmUIDynamicThemes();
  AppThemeMode _themeMode = AppThemeMode.system;
  AppThemePalette _themePalette = AppThemePalette.dynamic;

  Future<void> _initDynamicColors() async {
    final dynamicThemes = await PalmUIDynamicThemes.load();
    if (mounted) setState(() => _dynamic = dynamicThemes);
  }

  @override
  void initState() {
    super.initState();
    _initDynamicColors();
  }

  void _updateTheme({AppThemeMode? mode, AppThemePalette? palette}) {
    setState(() {
      if (mode != null) _themeMode = mode;
      if (palette != null) _themePalette = palette;
    });
  }

  @override
  Widget build(BuildContext context) {
    final platformBrightness = MediaQuery.platformBrightnessOf(context);
    final theme = resolvePalmTheme(
      mode: _themeMode,
      palette: _themePalette,
      platformBrightness: platformBrightness,
      dynamicThemes: _dynamic,
    );

    final baseTheme = theme.toThemeData();
    final materialTheme = baseTheme.copyWith(
      colorScheme: baseTheme.colorScheme.copyWith(
        secondaryContainer: theme.secondary,
        onSecondaryContainer: theme.secondaryForeground,
      ),
      navigationBarTheme: NavigationBarThemeData(
        backgroundColor: theme.card,
        indicatorColor: theme.primary.withValues(alpha: 0.16),
        iconTheme: WidgetStateProperty.resolveWith((states) {
          if (states.contains(WidgetState.selected)) {
            return IconThemeData(color: theme.primary);
          }
          return IconThemeData(color: theme.mutedForeground);
        }),
        labelTextStyle: WidgetStateProperty.resolveWith((states) {
          if (states.contains(WidgetState.selected)) {
            return TextStyle(
              color: theme.primary,
              fontSize: 12,
              fontWeight: FontWeight.w600,
            );
          }
          return TextStyle(
            color: theme.mutedForeground,
            fontSize: 12,
            fontWeight: FontWeight.w500,
          );
        }),
      ),
    );

    return PalmUITheme(
      data: theme,
      child: MaterialApp(
        title: 'DropZone',
        debugShowCheckedModeBanner: false,
        themeMode: _themeMode.toFlutterThemeMode(),
        theme: materialTheme,
        darkTheme: materialTheme,
        home: DropZoneHome(
          themeMode: _themeMode,
          themePalette: _themePalette,
          dynamicThemes: _dynamic,
          onThemeModeChanged: (m) => _updateTheme(mode: m),
          onThemePaletteChanged: (p) => _updateTheme(palette: p),
        ),
      ),
    );
  }
}

class DropZoneHome extends StatefulWidget {
  const DropZoneHome({
    super.key,
    required this.themeMode,
    required this.themePalette,
    required this.dynamicThemes,
    required this.onThemeModeChanged,
    required this.onThemePaletteChanged,
  });

  final AppThemeMode themeMode;
  final AppThemePalette themePalette;
  final PalmUIDynamicThemes dynamicThemes;
  final ValueChanged<AppThemeMode> onThemeModeChanged;
  final ValueChanged<AppThemePalette> onThemePaletteChanged;

  @override
  State<DropZoneHome> createState() => _DropZoneHomeState();
}

class _DropZoneHomeState extends State<DropZoneHome>
    with TickerProviderStateMixin {
  static const _method = MethodChannel('com.dropzone.app/engine');
  static const _events = EventChannel('com.dropzone.app/events');

  late final AnimationController _pulseController;
  late final AnimationController _waveController;
  ui.FragmentProgram? _waveProgram;
  ui.FragmentProgram? _lensProgram;
  StreamSubscription<dynamic>? _sub;

  int _tabIndex = 0;
  bool _hasPermissions = true;
  bool _discovering = false;
  bool _canDrawOverlays = false;
  Map<String, dynamic> _selfInfo = {};
  Map<String, dynamic> _settings = {};
  List<Map<String, dynamic>> _devices = [];
  List<Map<String, dynamic>> _transfers = [];
  List<Map<String, dynamic>> _trusted = [];
  final Map<String, Map<String, dynamic>> _progressMap = {};

  final List<Map<String, String>> _stagedFiles = [];
  Map<String, String>? _stagedFolder;
  String _statusText = 'Initializing local discovery...';
  bool _approvalSheetOpen = false;
  final List<Map<String, dynamic>> _pendingIncoming = [];
  Map<String, dynamic>? _activeNameDrop;
  Timer? _nameDropTimer;

  @override
  void initState() {
    super.initState();
    _pulseController = AnimationController(
      vsync: this,
      duration: const Duration(milliseconds: 2200),
    );
    _waveController = AnimationController(
      vsync: this,
      duration: const Duration(milliseconds: 1900),
    );
    _loadWaveShader();
    _subscribeEvents();
    _bootstrap();
  }

  Future<void> _loadWaveShader() async {
    try {
      final prog = await ui.FragmentProgram.fromAsset('shaders/namedrop_wave.frag');
      if (mounted) _waveProgram = prog;
    } catch (_) {
      // Fallback Canvas radial wave renders automatically when shader isn't loaded.
    }
    try {
      final lens = await ui.FragmentProgram.fromAsset('shaders/namedrop_lens.frag');
      if (mounted) _lensProgram = lens;
    } catch (_) {
      // Lens distortion is optional on backends without shader ImageFilter support.
    }
  }

  Future<void> _bootstrap() async {
    try {
      final granted = await _method.invokeMethod<bool>('hasPermissions') ?? false;
      final canOverlay = await _method.invokeMethod<bool>('canDrawOverlays') ?? false;
      final self = _toStringKeyMap(await _method.invokeMethod('getSelfInfo'));
      final settings = _toStringKeyMap(await _method.invokeMethod('getSettings'));
      final tx = _toMapList(await _method.invokeMethod('listTransfers', {'include_completed': true}));
      final trusted = _toMapList(await _method.invokeMethod('listTrusted'));
      if (!mounted) return;
      setState(() {
        _hasPermissions = granted;
        _canDrawOverlays = canOverlay;
        _selfInfo = self;
        _settings = settings;
        _transfers = tx;
        _trusted = trusted;
      });
      widget.onThemeModeChanged(AppThemeMode.fromId(settings['theme_mode']?.toString()));
      widget.onThemePaletteChanged(AppThemePalette.fromId(settings['theme_palette']?.toString()));
      if (granted) {
        await _startDiscovery();
      } else {
        await _requestAndStart();
      }
      final pendingShared = await _method.invokeMethod('getPendingSharedFiles');
      if (pendingShared is List && pendingShared.isNotEmpty) {
        _ingestSharedFiles(pendingShared);
      }
      final pendingNameDropId = await _method.invokeMethod<String>('getPendingNameDropDeviceId');
      if (pendingNameDropId != null && pendingNameDropId.isNotEmpty) {
        _handleNameDropShare(pendingNameDropId);
      }
    } catch (e) {
      if (!mounted) return;
      setState(() => _statusText = 'Setup unavailable: $e');
    }
  }

  Future<void> _requestAndStart() async {
    final ok = await _method.invokeMethod<bool>('requestPermissions') ?? false;
    if (!mounted) return;
    setState(() => _hasPermissions = ok);
    if (ok) {
      await _startDiscovery();
    } else {
      setState(() {
        _statusText = 'Bluetooth & nearby Wi-Fi permissions are required for automatic discovery.';
      });
    }
  }

  Future<void> _startDiscovery() async {
    final self = _toStringKeyMap(await _method.invokeMethod('startDiscovery'));
    if (!mounted) return;
    setState(() {
      _selfInfo = self;
      _discovering = self['running'] == true;
    });
    if (_discovering) _pulseController.repeat();
  }

  Future<void> _toggleDiscovery() async {
    if (_discovering) {
      await _method.invokeMethod('stopDiscovery');
      if (!mounted) return;
      _pulseController.stop();
      setState(() => _discovering = false);
    } else {
      if (!_hasPermissions) {
        await _requestAndStart();
      } else {
        await _startDiscovery();
      }
    }
  }

  void _subscribeEvents() {
    _sub = _events.receiveBroadcastStream().listen((dynamic raw) {
      if (!mounted || raw is! Map) return;
      final ev = _toStringKeyMap(raw);
      switch (ev['type']) {
        case 'self':
          final self = _toStringKeyMap(ev['self']);
          setState(() {
            _selfInfo = self;
            _discovering = self['running'] == true;
            _canDrawOverlays = self['can_draw_overlays'] == true;
            if (_discovering && !_pulseController.isAnimating) {
              _pulseController.repeat();
            } else if (!_discovering) {
              _pulseController.stop();
            }
          });
          break;
        case 'name_drop':
          _showInAppNameDrop(ev);
          break;
        case 'shared_files':
          final files = ev['files'];
          if (files is List && files.isNotEmpty) {
            _ingestSharedFiles(files);
          }
          break;
        case 'namedrop_share':
          final devId = ev['device_id']?.toString() ?? '';
          if (devId.isNotEmpty) {
            _handleNameDropShare(devId);
          }
          break;
        case 'devices':
          setState(() => _devices = _toMapList(ev['devices']));
          break;
        case 'status':
          final msg = ev['message']?.toString();
          if (msg != null && msg.isNotEmpty) {
            setState(() => _statusText = msg);
          }
          break;
        case 'transfer_state':
          final tx = _toStringKeyMap(ev['transfer']);
          final tid = tx['transfer_id']?.toString() ?? '';
          if (tid.isNotEmpty) {
            setState(() {
              final idx = _transfers.indexWhere((t) => t['transfer_id'] == tid);
              if (idx >= 0) {
                _transfers[idx] = tx;
              } else {
                _transfers.insert(0, tx);
              }
            });
          }
          break;
        case 'transfer_progress':
          final prog = _toStringKeyMap(ev['progress']);
          final tid = prog['transfer_id']?.toString() ?? '';
          if (tid.isNotEmpty) {
            setState(() => _progressMap[tid] = prog);
          }
          break;
        case 'transfer_incoming':
          _pendingIncoming.add(ev);
          _showNextApprovalSheet();
          break;
      }
    });
  }

  Future<void> _showNextApprovalSheet() async {
    if (_approvalSheetOpen || _pendingIncoming.isEmpty || !mounted) return;
    _approvalSheetOpen = true;
    try {
      while (_pendingIncoming.isNotEmpty && mounted) {
        final inc = _pendingIncoming.removeAt(0);
        final sender = _toStringKeyMap(inc['sender']);
        final files = _toMapList(inc['files']);
        final tid = inc['transfer_id']?.toString() ?? '';
        final totalBytes = (inc['total_size'] as num?)?.toInt() ?? 0;
        final fileCount = (inc['file_count'] as num?)?.toInt() ?? files.length;
        bool trustPeer = false;

        if (!mounted) break;
        final accepted = await showModalBottomSheet<bool>(
          context: context,
          isScrollControlled: true,
          useSafeArea: true,
          builder: (ctx) {
            return StatefulBuilder(
              builder: (ctx, setModalState) {
                return Padding(
                  padding: const EdgeInsets.fromLTRB(20, 18, 20, 24),
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        'Incoming Transfer',
                        style: Theme.of(ctx).textTheme.titleLarge?.copyWith(fontWeight: FontWeight.w600),
                      ),
                      const SizedBox(height: 6),
                      Text(
                        '${sender['name']} (${sender['os'].toString().toUpperCase()} ${sender['device_type']}) wants to send $fileCount file(s) • ${_formatBytes(totalBytes)}',
                        style: Theme.of(ctx).textTheme.bodyMedium,
                      ),
                      const SizedBox(height: 4),
                      Text(
                        'Safety Fingerprint: ${sender['fingerprint']}',
                        style: Theme.of(ctx).textTheme.labelMedium?.copyWith(
                              color: Theme.of(ctx).colorScheme.primary,
                              fontWeight: FontWeight.w600,
                            ),
                      ),
                      const SizedBox(height: 12),
                      ConstrainedBox(
                        constraints: const BoxConstraints(maxHeight: 180),
                        child: ListView.builder(
                          shrinkWrap: true,
                          itemCount: files.length,
                          itemBuilder: (_, i) {
                            final f = files[i];
                            return Padding(
                              padding: const EdgeInsets.symmetric(vertical: 3),
                              child: Row(
                                children: [
                                  const Icon(Icons.insert_drive_file_outlined, size: 16),
                                  const SizedBox(width: 8),
                                  Expanded(
                                    child: Text(
                                      f['rel_path']?.toString() ?? '',
                                      overflow: TextOverflow.ellipsis,
                                    ),
                                  ),
                                  const SizedBox(width: 8),
                                  Text(_formatBytes((f['size'] as num?)?.toInt() ?? 0)),
                                ],
                              ),
                            );
                          },
                        ),
                      ),
                      if (sender['trusted'] != true) ...[
                        const SizedBox(height: 8),
                        CheckboxListTile(
                          contentPadding: EdgeInsets.zero,
                          value: trustPeer,
                          onChanged: (v) => setModalState(() => trustPeer = v ?? false),
                          title: Text('Trust ${sender['name']}'),
                        ),
                      ],
                      const SizedBox(height: 14),
                      Row(
                        children: [
                          Expanded(
                            child: OutlinedButton(
                              onPressed: () => Navigator.of(ctx).pop(false),
                              child: const Text('Decline'),
                            ),
                          ),
                          const SizedBox(width: 12),
                          Expanded(
                            child: FilledButton(
                              onPressed: () => Navigator.of(ctx).pop(true),
                              child: const Text('Accept'),
                            ),
                          ),
                        ],
                      ),
                    ],
                  ),
                );
              },
            );
          },
        );

        if (accepted == true) {
          if (trustPeer) {
            await _method.invokeMethod('addTrusted', {
              'device_id': sender['device_id'],
              'display_name': sender['name'],
              'device_type': sender['device_type'],
              'os': sender['os'],
              'fingerprint': sender['fingerprint'],
              'auto_accept': false,
            });
            final trusted = _toMapList(await _method.invokeMethod('listTrusted'));
            if (mounted) setState(() => _trusted = trusted);
          }
          await _method.invokeMethod('acceptTransfer', {'transfer_id': tid});
          if (mounted) setState(() => _tabIndex = 1);
        } else {
          await _method.invokeMethod('rejectTransfer', {'transfer_id': tid});
        }
      }
    } finally {
      _approvalSheetOpen = false;
    }
  }

  Future<void> _pickFiles() async {
    final res = await _method.invokeMethod('pickFiles');
    if (res is List) {
      setState(() {
        for (final item in res) {
          if (item is Map) {
            final uri = item['uri']?.toString() ?? '';
            final name = item['name']?.toString() ?? 'file';
            if (uri.isNotEmpty && !_stagedFiles.any((e) => e['uri'] == uri)) {
              _stagedFiles.add({'uri': uri, 'name': name});
            }
          }
        }
      });
    }
  }

  Future<void> _pickFolder() async {
    final res = await _method.invokeMethod('pickFolder');
    if (res is Map) {
      setState(() {
        _stagedFolder = {
          'uri': res['uri']?.toString() ?? '',
          'name': res['name']?.toString() ?? 'Folder',
        };
      });
    }
  }

  Future<void> _sendToPeer(Map<String, dynamic> peer) async {
    if (_stagedFiles.isEmpty && _stagedFolder == null) {
      await _pickFiles();
      if (_stagedFiles.isEmpty && _stagedFolder == null) return;
    }

    try {
      await _method.invokeMethod('sendTransfer', {
        'device_id': peer['device_id'],
        'file_uris': _stagedFiles.map((e) => e['uri']!).toList(),
        'folder_uri': _stagedFolder?['uri'],
      });
      if (!mounted) return;
      setState(() {
        _stagedFiles.clear();
        _stagedFolder = null;
        _tabIndex = 1;
      });
    } on PlatformException catch (e) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(behavior: SnackBarBehavior.floating, content: Text(e.message ?? 'Transfer failed')),
      );
    }
  }

  void _ingestSharedFiles(List<dynamic> items) {
    if (!mounted) return;
    int added = 0;
    setState(() {
      for (final item in items) {
        if (item is Map) {
          final uri = item['uri']?.toString() ?? '';
          final name = item['name']?.toString() ?? 'file';
          if (uri.isNotEmpty && !_stagedFiles.any((e) => e['uri'] == uri)) {
            _stagedFiles.add({'uri': uri, 'name': name});
            added++;
          }
        }
      }
      _tabIndex = 0;
    });
    if (added > 0) {
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          behavior: SnackBarBehavior.floating,
          content: Text('$added item(s) ready to share — tap a nearby device'),
        ),
      );
    }
  }

  void _handleNameDropShare(String deviceId) {
    if (!mounted) return;
    setState(() => _tabIndex = 0);
    final dev = _devices.cast<Map<String, dynamic>?>().firstWhere(
          (d) => d?['device_id']?.toString() == deviceId,
          orElse: () => null,
        );
    if (dev != null) {
      _sendToPeer(dev);
    } else {
      _pickFiles();
    }
  }

  void _showInAppNameDrop(Map<String, dynamic> ev) {
    if (!mounted) return;
    _nameDropTimer?.cancel();
    setState(() => _activeNameDrop = ev);
    _waveController.forward(from: 0.0);
    _nameDropTimer = Timer(const Duration(milliseconds: 4200), _dismissNameDrop);
  }

  void _dismissNameDrop() {
    _nameDropTimer?.cancel();
    if (!mounted) return;
    setState(() => _activeNameDrop = null);
  }

  Future<void> _setThemeMode(AppThemeMode mode) async {
    widget.onThemeModeChanged(mode);
    final next = _toStringKeyMap(
      await _method.invokeMethod('updateSettings', {'theme_mode': mode.id}),
    );
    if (mounted && next.isNotEmpty) setState(() => _settings = next);
  }

  Future<void> _setThemePalette(AppThemePalette palette) async {
    widget.onThemePaletteChanged(palette);
    final next = _toStringKeyMap(
      await _method.invokeMethod('updateSettings', {'theme_palette': palette.id}),
    );
    if (mounted && next.isNotEmpty) setState(() => _settings = next);
  }

  @override
  void dispose() {
    _nameDropTimer?.cancel();
    _sub?.cancel();
    _pulseController.dispose();
    _waveController.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final activeTransfers = _transfers.where((t) => !_isTerminal(t['state']?.toString())).toList();
    final historyTransfers = _transfers.where((t) => _isTerminal(t['state']?.toString())).toList();

    return Stack(
      children: [
        Scaffold(
      appBar: AppBar(
        backgroundColor: Colors.transparent,
        scrolledUnderElevation: 0,
        title: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            Image.asset(
              'assets/images/dropzone_logo.png',
              width: 26,
              height: 26,
            ),
            const SizedBox(width: 8),
            const Text(
              'DropZone',
              style: TextStyle(fontWeight: FontWeight.w600, letterSpacing: -0.3),
            ),
          ],
        ),
        actions: [
          IconButton(
            tooltip: 'Appearance & Theme',
            icon: const Icon(Icons.palette_outlined),
            onPressed: () => showThemeSelectorSheet(
              context,
              mode: widget.themeMode,
              palette: widget.themePalette,
              dynamicThemes: widget.dynamicThemes,
              onModeChanged: _setThemeMode,
              onPaletteChanged: _setThemePalette,
            ),
          ),
        ],
      ),
      bottomNavigationBar: NavigationBar(
        selectedIndex: _tabIndex,
        onDestinationSelected: (idx) => setState(() => _tabIndex = idx),
        destinations: [
          const NavigationDestination(icon: Icon(Icons.wifi_tethering_rounded), label: 'Nearby'),
          NavigationDestination(
            icon: Badge(
              isLabelVisible: activeTransfers.isNotEmpty,
              label: Text('${activeTransfers.length}'),
              child: const Icon(Icons.swap_vert_rounded),
            ),
            label: 'Transfers',
          ),
          const NavigationDestination(icon: Icon(Icons.history_rounded), label: 'History'),
          const NavigationDestination(icon: Icon(Icons.tune_rounded), label: 'Settings'),
        ],
      ),
      body: SafeArea(
        child: switch (_tabIndex) {
          0 => NearbyPage(
              selfInfo: _selfInfo,
              discovering: _discovering,
              hasPermissions: _hasPermissions,
              devices: _devices,
              stagedFiles: _stagedFiles,
              stagedFolder: _stagedFolder,
              statusText: _statusText,
              pulseController: _pulseController,
              onPickFiles: _pickFiles,
              onPickFolder: _pickFolder,
              onClearStaged: () => setState(() {
                _stagedFiles.clear();
                _stagedFolder = null;
              }),
              onRequestPermissions: _requestAndStart,
              onSendToPeer: _sendToPeer,
              onToggleDiscovery: _toggleDiscovery,
            ),
          1 => _buildTransfersTab(context, activeTransfers),
          2 => _buildHistoryTab(context, historyTransfers),
          _ => _buildSettingsTab(context),
        },
      ),
    ),
        if (_activeNameDrop != null)
          NameDropWaveOverlay(
            data: _activeNameDrop!,
            controller: _waveController,
            program: _waveProgram,
            lensProgram: _lensProgram,
            stagedCount: _stagedFiles.length + (_stagedFolder != null ? 1 : 0),
            onDismiss: _dismissNameDrop,
            onShareTap: () {
              final id = _activeNameDrop?['device_id']?.toString() ?? '';
              final dev = _devices.cast<Map<String, dynamic>?>().firstWhere(
                    (d) => d?['device_id']?.toString() == id,
                    orElse: () => null,
                  );
              _dismissNameDrop();
              if (dev != null) {
                _sendToPeer(dev);
              } else {
                _pickFiles();
              }
            },
          ),
      ],
    );
  }


  Widget _buildTransfersTab(BuildContext context, List<Map<String, dynamic>> active) {
    if (active.isEmpty) {
      return const Center(child: Text('No active transfers'));
    }
    return ListView.builder(
      padding: const EdgeInsets.all(16),
      itemCount: active.length,
      itemBuilder: (ctx, i) {
        final tx = active[i];
        final tid = tx['transfer_id']?.toString() ?? '';
        final prog = _progressMap[tid];
        final total = (tx['total_bytes'] as num?)?.toInt() ?? 1;
        final done = (prog?['bytes_transferred'] as num?)?.toInt() ?? (tx['bytes_transferred'] as num?)?.toInt() ?? 0;
        final speed = (prog?['speed_bytes_per_sec'] as num?)?.toInt() ?? 0;
        final eta = (prog?['eta_seconds'] as num?)?.toInt() ?? 0;
        final state = tx['state']?.toString() ?? 'transferring';
        final ratio = total > 0 ? (done / total).clamp(0.0, 1.0) : 0.0;

        return Card(
          margin: const EdgeInsets.only(bottom: 10),
          child: Padding(
            padding: const EdgeInsets.all(14),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  '${tx['direction'] == 'send' ? 'Sending to' : 'Receiving from'} ${tx['peer_name']}',
                  style: Theme.of(ctx).textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w600),
                ),
                const SizedBox(height: 4),
                Text(
                  '${tx['file_count']} file(s) • ${_formatBytes(done)} / ${_formatBytes(total)}${speed > 0 ? ' • ${_formatBytes(speed)}/s • ETA ${eta}s' : ' • $state'}',
                  style: Theme.of(ctx).textTheme.bodySmall?.copyWith(
                        fontFeatures: const [FontFeature.tabularFigures()],
                      ),
                ),
                const SizedBox(height: 10),
                LinearProgressIndicator(value: ratio),
                const SizedBox(height: 10),
                Row(
                  mainAxisAlignment: MainAxisAlignment.end,
                  children: [
                    if (state == 'paused' && tx['direction'] == 'send')
                      TextButton(
                        onPressed: () => _method.invokeMethod('resumeTransfer', {'transfer_id': tid}),
                        child: const Text('Resume'),
                      )
                    else if (state == 'transferring')
                      TextButton(
                        onPressed: () => _method.invokeMethod('pauseTransfer', {'transfer_id': tid}),
                        child: const Text('Pause'),
                      ),
                    TextButton(
                      onPressed: () => _method.invokeMethod('cancelTransfer', {'transfer_id': tid}),
                      child: const Text('Cancel'),
                    ),
                  ],
                ),
              ],
            ),
          ),
        );
      },
    );
  }

  Widget _buildHistoryTab(BuildContext context, List<Map<String, dynamic>> history) {
    if (history.isEmpty) {
      return const Center(child: Text('No transfer history yet'));
    }
    return ListView.builder(
      padding: const EdgeInsets.all(16),
      itemCount: history.length,
      itemBuilder: (ctx, i) {
        final tx = history[i];
        final state = (tx['state']?.toString() ?? '').toUpperCase();
        return Card(
          margin: const EdgeInsets.only(bottom: 8),
          child: ListTile(
            leading: Icon(
              tx['direction'] == 'send' ? Icons.call_made_rounded : Icons.call_received_rounded,
            ),
            title: Text('${tx['direction'] == 'send' ? 'Sent to' : 'Received from'} ${tx['peer_name']}'),
            subtitle: Text('${tx['file_count']} file(s) • ${_formatBytes((tx['total_bytes'] as num?)?.toInt() ?? 0)} • $state'),
          ),
        );
      },
    );
  }

  Widget _buildSettingsTab(BuildContext context) {
    final nameCtrl = TextEditingController(text: _settings['device_name']?.toString() ?? '');
    final visibility = _settings['visibility']?.toString() ?? 'everyone';
    final autoAccept = _settings['auto_accept_trusted'] == true;
    final treeUri = _settings['download_tree_uri']?.toString() ?? '';

    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        PalmUICard(
          title: const Text('Appearance'),
          description: const Text('Choose light/dark mode and PalmUI color theme'),
          child: ThemeSelectorContent(
            mode: widget.themeMode,
            palette: widget.themePalette,
            dynamicThemes: widget.dynamicThemes,
            onModeChanged: _setThemeMode,
            onPaletteChanged: _setThemePalette,
          ),
        ),
        const SizedBox(height: 12),
        Card(
          child: Padding(
            padding: const EdgeInsets.all(14),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                const Text('Device Name', style: TextStyle(fontWeight: FontWeight.w600)),
                const SizedBox(height: 8),
                Row(
                  children: [
                    Expanded(child: TextField(controller: nameCtrl)),
                    const SizedBox(width: 8),
                    FilledButton(
                      onPressed: () async {
                        final next = _toStringKeyMap(await _method.invokeMethod('updateSettings', {'device_name': nameCtrl.text}));
                        if (mounted) setState(() => _settings = next);
                      },
                      child: const Text('Save'),
                    ),
                  ],
                ),
                const SizedBox(height: 16),
                const Text('Visibility', style: TextStyle(fontWeight: FontWeight.w600)),
                const SizedBox(height: 6),
                SegmentedButton<String>(
                  segments: const [
                    ButtonSegment(value: 'everyone', label: Text('Everyone')),
                    ButtonSegment(value: 'trusted_only', label: Text('Trusted')),
                    ButtonSegment(value: 'hidden', label: Text('Hidden')),
                  ],
                  selected: {visibility},
                  onSelectionChanged: (s) async {
                    final next = _toStringKeyMap(await _method.invokeMethod('updateSettings', {'visibility': s.first}));
                    if (mounted) setState(() => _settings = next);
                  },
                ),
              ],
            ),
          ),
        ),
        const SizedBox(height: 12),
        Card(
          child: Column(
            children: [
              ListTile(
                title: const Text('Save Location'),
                subtitle: Text(treeUri.isEmpty ? 'Default: Downloads/DropZone' : 'Custom SAF Folder Selected'),
                trailing: OutlinedButton(
                  onPressed: () async {
                    final res = await _method.invokeMethod('pickDownloadFolder');
                    if (res is Map && mounted) {
                      setState(() => _settings = _toStringKeyMap(res));
                    }
                  },
                  child: const Text('Choose'),
                ),
              ),
              SwitchListTile(
                title: const Text('Auto-accept from trusted devices'),
                subtitle: const Text('Disabled by default for security'),
                value: autoAccept,
                onChanged: (val) async {
                  final next = _toStringKeyMap(await _method.invokeMethod('updateSettings', {'auto_accept_trusted': val}));
                  if (mounted) setState(() => _settings = next);
                },
              ),
            ],
          ),
        ),
        const SizedBox(height: 12),
        Card(
          child: Column(
            children: [
              SwitchListTile(
                title: const Text('Always-Ready Background Service'),
                subtitle: const Text('Keep nearby BLE & Wi-Fi discovery running outside the app'),
                value: _settings['background_service_enabled'] != false,
                onChanged: (val) async {
                  final next = _toStringKeyMap(
                    await _method.invokeMethod('updateSettings', {'background_service_enabled': val}),
                  );
                  if (mounted) setState(() => _settings = next);
                },
              ),
              SwitchListTile(
                title: const Text('NameDrop Proximity Wave'),
                subtitle: const Text('Trigger edge wave + haptic feedback when a device is brought very close'),
                value: _settings['namedrop_enabled'] != false,
                onChanged: (val) async {
                  final next = _toStringKeyMap(
                    await _method.invokeMethod('updateSettings', {'namedrop_enabled': val}),
                  );
                  if (mounted) setState(() => _settings = next);
                },
              ),
              ListTile(
                title: const Text('Outside-the-App Wave Permission'),
                subtitle: Text(
                  _canDrawOverlays
                      ? 'Granted — NameDrop wave displays over other apps'
                      : 'Allow "Display over other apps" to render outside DropZone',
                ),
                trailing: OutlinedButton(
                  onPressed: () async {
                    await _method.invokeMethod('requestOverlayPermission');
                    await Future<void>.delayed(const Duration(milliseconds: 800));
                    final ok = await _method.invokeMethod<bool>('canDrawOverlays') ?? false;
                    if (mounted) setState(() => _canDrawOverlays = ok);
                  },
                  child: Text(_canDrawOverlays ? 'Enabled' : 'Grant'),
                ),
              ),
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 4, 16, 14),
                child: Row(
                  children: [
                    Expanded(
                      child: OutlinedButton.icon(
                        onPressed: () => _method.invokeMethod('triggerNameDropTest', {'outside_overlay': false}),
                        icon: const Icon(Icons.waves_rounded, size: 18),
                        label: const Text('Preview In-App'),
                      ),
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: FilledButton.tonalIcon(
                        onPressed: () async {
                          final ok = await _method.invokeMethod<bool>(
                                'triggerNameDropTest',
                                {'outside_overlay': true},
                              ) ??
                              false;
                          if (!ok && context.mounted) {
                            ScaffoldMessenger.of(context).showSnackBar(
                              SnackBar(
                                behavior: SnackBarBehavior.floating,
                                content: const Text('Grant "Display over other apps" to preview the system overlay.'),
                                action: SnackBarAction(
                                  label: 'Grant',
                                  onPressed: () => _method.invokeMethod('requestOverlayPermission'),
                                ),
                              ),
                            );
                          }
                        },
                        icon: const Icon(Icons.layers_rounded, size: 18),
                        label: const Text('Preview Overlay'),
                      ),
                    ),
                  ],
                ),
              ),
            ],
          ),
        ),
        const SizedBox(height: 12),
        Card(
          child: Padding(
            padding: const EdgeInsets.all(14),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                const Text('Trusted Devices', style: TextStyle(fontWeight: FontWeight.w600)),
                const SizedBox(height: 8),
                if (_trusted.isEmpty)
                  const Text('No trusted devices yet.')
                else
                  ..._trusted.map((p) => ListTile(
                        contentPadding: EdgeInsets.zero,
                        title: Text(p['display_name']?.toString() ?? 'Peer'),
                        subtitle: Text('${p['os']} • ${p['fingerprint']}'),
                        trailing: IconButton(
                          icon: const Icon(Icons.delete_outline),
                          onPressed: () async {
                            await _method.invokeMethod('removeTrusted', {'device_id': p['device_id']});
                            final list = _toMapList(await _method.invokeMethod('listTrusted'));
                            if (mounted) setState(() => _trusted = list);
                          },
                        ),
                      )),
              ],
            ),
          ),
        ),
      ],
    );
  }

  static bool _isTerminal(String? state) =>
      state == 'completed' || state == 'failed' || state == 'cancelled' || state == 'declined';

  static Map<String, dynamic> _toStringKeyMap(dynamic raw) {
    if (raw is! Map) return {};
    return raw.map((k, v) => MapEntry(k.toString(), v));
  }

  static List<Map<String, dynamic>> _toMapList(dynamic raw) {
    if (raw is! List) return [];
    return raw.whereType<Map>().map(_toStringKeyMap).toList();
  }

  static String _formatBytes(int bytes) {
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    double v = bytes.toDouble();
    int i = 0;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return i == 0 ? '$bytes B' : '${v.toStringAsFixed(1)} ${units[i]}';
  }
}






class NameDropWaveOverlay extends StatelessWidget {
  const NameDropWaveOverlay({
    super.key,
    required this.data,
    required this.controller,
    required this.program,
    required this.lensProgram,
    required this.stagedCount,
    required this.onDismiss,
    required this.onShareTap,
  });

  final Map<String, dynamic> data;
  final AnimationController controller;
  final ui.FragmentProgram? program;
  final ui.FragmentProgram? lensProgram;
  final int stagedCount;
  final VoidCallback onDismiss;
  final VoidCallback onShareTap;

  @override
  Widget build(BuildContext context) {
    final theme = PalmUITheme.of(context);
    final peerName = data['peer_name']?.toString() ?? 'Nearby Phone';
    final peerOs = (data['peer_os']?.toString() ?? 'android').toUpperCase();
    final rssi = data['rssi']?.toString() ?? '-45';
    final accentColor = Color.lerp(theme.primary, theme.accentForeground, 0.35) ?? theme.primary;
    final supportsShaderFilter = lensProgram != null && ui.ImageFilter.isShaderFilterSupported;

    return Positioned.fill(
      child: Material(
        color: Colors.transparent,
        child: GestureDetector(
          onTap: onDismiss,
          child: Stack(
            children: [
              if (supportsShaderFilter)
                Positioned.fill(
                  child: IgnorePointer(
                    child: AnimatedBuilder(
                      animation: controller,
                      builder: (context, _) {
                        final progress = Curves.easeOutCubic.transform(controller.value);
                        final lensShader = lensProgram!.fragmentShader();
                        // uSize (0,1) and uTexture (sampler) are bound by ImageFilter.shader;
                        // remaining float uniforms start at index 2.
                        lensShader.setFloat(2, controller.value * 1.9);
                        lensShader.setFloat(3, progress);
                        lensShader.setFloat(4, 1.0);
                        return ClipRect(
                          child: BackdropFilter(
                            filter: ui.ImageFilter.shader(lensShader),
                            child: const SizedBox.expand(),
                          ),
                        );
                      },
                    ),
                  ),
                ),
              Positioned.fill(
                child: IgnorePointer(
                  child: AnimatedBuilder(
                    animation: controller,
                    builder: (context, _) => CustomPaint(
                      painter: WaveShaderPainter(
                        progress: Curves.easeOutCubic.transform(controller.value),
                        timeSec: controller.value * 1.9,
                        program: program,
                        primaryColor: theme.primary,
                        accentColor: accentColor,
                      ),
                    ),
                  ),
                ),
              ),
              SafeArea(
                child: Padding(
                  padding: const EdgeInsets.fromLTRB(16, 14, 16, 0),
                  child: TweenAnimationBuilder<double>(
                    tween: Tween(begin: 0.0, end: 1.0),
                    duration: const Duration(milliseconds: 380),
                    curve: Curves.easeOutBack,
                    builder: (context, t, child) => Transform.translate(
                      offset: Offset(0, (1 - t) * -28),
                      child: Opacity(opacity: t.clamp(0.0, 1.0), child: child),
                    ),
                    child: Container(
                      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 14),
                      decoration: BoxDecoration(
                        color: theme.popover.withValues(alpha: 0.96),
                        borderRadius: BorderRadius.circular(24),
                        border: Border.all(
                          color: theme.primary.withValues(alpha: 0.45),
                          width: 1.2,
                        ),
                        boxShadow: [
                          BoxShadow(
                            color: theme.primary.withValues(alpha: 0.28),
                            blurRadius: 24,
                            spreadRadius: 1,
                          ),
                        ],
                      ),
                      child: Row(
                        children: [
                          Container(
                            width: 44,
                            height: 44,
                            decoration: BoxDecoration(
                              shape: BoxShape.circle,
                              gradient: LinearGradient(
                                colors: [theme.primary, accentColor],
                              ),
                            ),
                            child: Icon(
                              Icons.waves_rounded,
                              color: theme.primaryForeground,
                            ),
                          ),
                          const SizedBox(width: 14),
                          Expanded(
                            child: Column(
                              mainAxisSize: MainAxisSize.min,
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                Text(
                                  'NAMEDROP • ${(int.tryParse(rssi) ?? -38) >= -38 ? 'TOUCHING' : 'CLOSE'}',
                                  style: TextStyle(
                                    color: theme.primary,
                                    fontWeight: FontWeight.w700,
                                    fontSize: 10.5,
                                    letterSpacing: 0.8,
                                  ),
                                ),
                                const SizedBox(height: 1),
                                Text(
                                  peerName,
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: TextStyle(
                                    color: theme.popoverForeground,
                                    fontWeight: FontWeight.w700,
                                    fontSize: 16,
                                  ),
                                ),
                                const SizedBox(height: 2),
                                Text(
                                  '$peerOs • $rssi dBm',
                                  style: TextStyle(
                                    color: theme.mutedForeground,
                                    fontSize: 12,
                                  ),
                                ),
                              ],
                            ),
                          ),
                          PalmUIButton(
                            size: PalmUIButtonSize.sm,
                            onPressed: onShareTap,
                            child: Text(stagedCount > 0 ? 'Send ($stagedCount)' : 'Share'),
                          ),
                          const SizedBox(width: 6),
                          IconButton(
                            visualDensity: VisualDensity.compact,
                            onPressed: onDismiss,
                            icon: Icon(
                              Icons.close_rounded,
                              size: 18,
                              color: theme.mutedForeground,
                            ),
                          ),
                        ],
                      ),
                    ),
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class WaveShaderPainter extends CustomPainter {
  WaveShaderPainter({
    required this.progress,
    required this.timeSec,
    required this.program,
    required this.primaryColor,
    required this.accentColor,
  });

  final double progress;
  final double timeSec;
  final ui.FragmentProgram? program;
  final Color primaryColor;
  final Color accentColor;

  @override
  void paint(Canvas canvas, Size size) {
    if (size.isEmpty) return;
    if (program != null) {
      final shader = program!.fragmentShader();
      shader.setFloat(0, size.width);
      shader.setFloat(1, size.height);
      shader.setFloat(2, timeSec);
      shader.setFloat(3, progress);
      shader.setFloat(4, 1.0);
      shader.setFloat(5, primaryColor.r);
      shader.setFloat(6, primaryColor.g);
      shader.setFloat(7, primaryColor.b);
      shader.setFloat(8, accentColor.r);
      shader.setFloat(9, accentColor.g);
      shader.setFloat(10, accentColor.b);
      canvas.drawRect(Offset.zero & size, Paint()..shader = shader);
      return;
    }

    final origin = Offset(size.width / 2, 0);
    final maxR = math.sqrt(size.width * size.width * 0.36 + size.height * size.height * 0.81);
    final r = (0.04 + 0.96 * progress) * maxR;
    final fade = (1.0 - progress).clamp(0.0, 1.0);
    canvas.drawCircle(
      origin,
      r,
      Paint()
        ..style = PaintingStyle.stroke
        ..strokeWidth = 14 * fade
        ..color = primaryColor.withValues(alpha: 0.75 * fade),
    );
  }

  @override
  bool shouldRepaint(covariant WaveShaderPainter oldDelegate) =>
      oldDelegate.progress != progress ||
      oldDelegate.timeSec != timeSec ||
      oldDelegate.primaryColor != primaryColor ||
      oldDelegate.accentColor != accentColor;
}
