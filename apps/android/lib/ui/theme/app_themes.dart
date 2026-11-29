// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:palm_ui/dynamic_color.dart';
import 'package:palm_ui/palm_ui.dart';

enum AppThemeMode {
  system('system', 'System', Icons.brightness_auto_rounded),
  light('light', 'Light', Icons.light_mode_rounded),
  dark('dark', 'Dark', Icons.dark_mode_rounded);

  const AppThemeMode(this.id, this.label, this.icon);
  final String id;
  final String label;
  final IconData icon;

  static AppThemeMode fromId(String? id) => values.firstWhere(
        (m) => m.id == id,
        orElse: () => AppThemeMode.system,
      );

  ThemeMode toFlutterThemeMode() => switch (this) {
        AppThemeMode.system => ThemeMode.system,
        AppThemeMode.light => ThemeMode.light,
        AppThemeMode.dark => ThemeMode.dark,
      };

  Brightness resolveBrightness(Brightness platformBrightness) => switch (this) {
        AppThemeMode.system => platformBrightness,
        AppThemeMode.light => Brightness.light,
        AppThemeMode.dark => Brightness.dark,
      };
}

enum AppThemePalette {
  dynamic('dynamic', 'Dynamic', null),
  neutral('neutral', 'Monochrome', Color(0xFF18181B)),
  ocean('ocean', 'Ocean', Color(0xFF0284C7)),
  indigo('indigo', 'Indigo', Color(0xFF4F46E5)),
  rose('rose', 'Rose', Color(0xFFE11D48)),
  amber('amber', 'Amber', Color(0xFFD97706));

  const AppThemePalette(this.id, this.label, this.seedColor);
  final String id;
  final String label;
  final Color? seedColor;

  static AppThemePalette fromId(String? id) => values.firstWhere(
        (p) => p.id == id,
        orElse: () => AppThemePalette.dynamic,
      );
}

PalmUIThemeData resolvePalmTheme({
  required AppThemeMode mode,
  required AppThemePalette palette,
  required Brightness platformBrightness,
  required PalmUIDynamicThemes dynamicThemes,
}) {
  final brightness = mode.resolveBrightness(platformBrightness);
  const radius = 14.0;

  if (palette == AppThemePalette.dynamic) {
    if (dynamicThemes.isAvailable) {
      return dynamicThemes.resolve(brightness).copyWith(radius: radius);
    }
    return (brightness == Brightness.dark
            ? PalmUIThemeData.dark()
            : PalmUIThemeData.light())
        .copyWith(radius: radius);
  }

  if (palette == AppThemePalette.neutral) {
    return (brightness == Brightness.dark
            ? PalmUIThemeData.dark()
            : PalmUIThemeData.light())
        .copyWith(radius: radius);
  }

  final scheme = ColorScheme.fromSeed(
    seedColor: palette.seedColor!,
    brightness: brightness,
  );
  return PalmUIThemeData.fromColorScheme(scheme, radius: radius);
}

Color palettePreviewColor(
  AppThemePalette palette,
  Brightness brightness,
  PalmUIDynamicThemes dynamicThemes,
) {
  if (palette == AppThemePalette.dynamic) {
    if (dynamicThemes.isAvailable) {
      return dynamicThemes.resolve(brightness).primary;
    }
    return brightness == Brightness.dark
        ? PalmUIThemeData.dark().primary
        : PalmUIThemeData.light().primary;
  }
  if (palette == AppThemePalette.neutral) {
    return brightness == Brightness.dark
        ? const Color(0xFFE4E4E7)
        : const Color(0xFF18181B);
  }
  return palette.seedColor!;
}

class ThemeSelectorContent extends StatelessWidget {
  const ThemeSelectorContent({
    super.key,
    required this.mode,
    required this.palette,
    required this.dynamicThemes,
    required this.onModeChanged,
    required this.onPaletteChanged,
  });

  final AppThemeMode mode;
  final AppThemePalette palette;
  final PalmUIDynamicThemes dynamicThemes;
  final ValueChanged<AppThemeMode> onModeChanged;
  final ValueChanged<AppThemePalette> onPaletteChanged;

  @override
  Widget build(BuildContext context) {
    final theme = PalmUITheme.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      mainAxisSize: MainAxisSize.min,
      children: [
        Text(
          'Theme Mode',
          style: TextStyle(
            color: theme.cardForeground,
            fontSize: 13,
            fontWeight: FontWeight.w600,
          ),
        ),
        const SizedBox(height: 8),
        Row(
          children: [
            for (var i = 0; i < AppThemeMode.values.length; i++) ...[
              if (i > 0) const SizedBox(width: 8),
              Expanded(
                child: _ModeChip(
                  mode: AppThemeMode.values[i],
                  selected: AppThemeMode.values[i] == mode,
                  onTap: () => onModeChanged(AppThemeMode.values[i]),
                ),
              ),
            ],
          ],
        ),
        const SizedBox(height: 16),
        Text(
          'Color Theme',
          style: TextStyle(
            color: theme.cardForeground,
            fontSize: 13,
            fontWeight: FontWeight.w600,
          ),
        ),
        const SizedBox(height: 10),
        Wrap(
          spacing: 8,
          runSpacing: 8,
          children: [
            for (final p in AppThemePalette.values)
              _PaletteChip(
                palette: p,
                selected: p == palette,
                previewColor: palettePreviewColor(
                  p,
                  theme.brightness,
                  dynamicThemes,
                ),
                subtitle: p == AppThemePalette.dynamic && !dynamicThemes.isAvailable
                    ? 'Fallback'
                    : null,
                onTap: () => onPaletteChanged(p),
              ),
          ],
        ),
      ],
    );
  }
}

class _ModeChip extends StatelessWidget {
  const _ModeChip({
    required this.mode,
    required this.selected,
    required this.onTap,
  });

  final AppThemeMode mode;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = PalmUITheme.of(context);
    return Material(
      type: MaterialType.transparency,
      child: InkWell(
        borderRadius: BorderRadius.circular(theme.radius - 2),
        onTap: onTap,
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 160),
          padding: const EdgeInsets.symmetric(vertical: 10, horizontal: 8),
          decoration: BoxDecoration(
            color: selected ? theme.primary : theme.secondary,
            borderRadius: BorderRadius.circular(theme.radius - 2),
            border: Border.all(
              color: selected ? theme.primary : theme.border,
            ),
          ),
          child: Row(
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              Icon(
                mode.icon,
                size: 16,
                color: selected
                    ? theme.primaryForeground
                    : theme.secondaryForeground,
              ),
              const SizedBox(width: 6),
              Flexible(
                child: Text(
                  mode.label,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: 12.5,
                    fontWeight: FontWeight.w600,
                    color: selected
                        ? theme.primaryForeground
                        : theme.secondaryForeground,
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

class _PaletteChip extends StatelessWidget {
  const _PaletteChip({
    required this.palette,
    required this.selected,
    required this.previewColor,
    required this.onTap,
    this.subtitle,
  });

  final AppThemePalette palette;
  final bool selected;
  final Color previewColor;
  final VoidCallback onTap;
  final String? subtitle;

  @override
  Widget build(BuildContext context) {
    final theme = PalmUITheme.of(context);
    return Material(
      type: MaterialType.transparency,
      child: InkWell(
        borderRadius: BorderRadius.circular(theme.radius),
        onTap: onTap,
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 160),
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
          decoration: BoxDecoration(
            color: selected ? theme.accent : theme.background,
            borderRadius: BorderRadius.circular(theme.radius),
            border: Border.all(
              color: selected ? theme.primary : theme.border,
              width: selected ? 1.6 : 1.0,
            ),
          ),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Container(
                width: 16,
                height: 16,
                decoration: BoxDecoration(
                  color: previewColor,
                  shape: BoxShape.circle,
                  border: Border.all(
                    color: theme.border,
                    width: 1,
                  ),
                ),
                child: selected
                    ? Icon(
                        Icons.check_rounded,
                        size: 11,
                        color: previewColor.computeLuminance() > 0.5
                            ? Colors.black
                            : Colors.white,
                      )
                    : null,
              ),
              const SizedBox(width: 8),
              Text(
                subtitle == null ? palette.label : '${palette.label} ($subtitle)',
                style: TextStyle(
                  fontSize: 12.5,
                  fontWeight: selected ? FontWeight.w600 : FontWeight.w500,
                  color: selected ? theme.accentForeground : theme.foreground,
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

Future<void> showThemeSelectorSheet(
  BuildContext context, {
  required AppThemeMode mode,
  required AppThemePalette palette,
  required PalmUIDynamicThemes dynamicThemes,
  required ValueChanged<AppThemeMode> onModeChanged,
  required ValueChanged<AppThemePalette> onPaletteChanged,
}) {
  return showModalBottomSheet<void>(
    context: context,
    useSafeArea: true,
    isScrollControlled: true,
    builder: (ctx) {
      var currentMode = mode;
      var currentPalette = palette;
      return StatefulBuilder(
        builder: (ctx, setSheetState) {
          final theme = PalmUITheme.of(ctx);
          return Container(
            color: theme.popover,
            padding: const EdgeInsets.fromLTRB(20, 18, 20, 24),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Icon(Icons.palette_outlined, color: theme.primary, size: 20),
                    const SizedBox(width: 10),
                    Text(
                      'Appearance',
                      style: TextStyle(
                        color: theme.popoverForeground,
                        fontSize: 18,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                    const Spacer(),
                    IconButton(
                      onPressed: () => Navigator.of(ctx).pop(),
                      icon: Icon(Icons.close_rounded, color: theme.mutedForeground),
                    ),
                  ],
                ),
                const SizedBox(height: 12),
                ThemeSelectorContent(
                  mode: currentMode,
                  palette: currentPalette,
                  dynamicThemes: dynamicThemes,
                  onModeChanged: (m) {
                    setSheetState(() => currentMode = m);
                    onModeChanged(m);
                  },
                  onPaletteChanged: (p) {
                    setSheetState(() => currentPalette = p);
                    onPaletteChanged(p);
                  },
                ),
              ],
            ),
          );
        },
      );
    },
  );
}
