import 'package:material_ui/material_ui.dart';

class RadarAvatar extends StatelessWidget {
  const RadarAvatar({super.key, 
    required this.active,
    required this.controller,
    required this.color,
  });

  final bool active;
  final AnimationController controller;
  final Color color;

  @override
  Widget build(BuildContext context) {
    return SizedBox(
      width: 48,
      height: 48,
      child: Stack(
        alignment: Alignment.center,
        children: [
          if (active)
            AnimatedBuilder(
              animation: controller,
              builder: (context, _) {
                final t = controller.value;
                return Container(
                  width: 34 + (t * 14),
                  height: 34 + (t * 14),
                  decoration: BoxDecoration(
                    shape: BoxShape.circle,
                    border: Border.all(
                      color: color.withValues(alpha: (1 - t) * 0.45),
                      width: 1.5,
                    ),
                  ),
                );
              },
            ),
          Container(
            width: 38,
            height: 38,
            decoration: BoxDecoration(
              color: color.withValues(alpha: 0.12),
              shape: BoxShape.circle,
            ),
            child: Icon(Icons.wifi_tethering_rounded, color: color, size: 20),
          ),
        ],
      ),
    );
  }
}

