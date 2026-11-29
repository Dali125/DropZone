import 'package:flutter_test/flutter_test.dart';
import 'package:dropzone_app/main.dart';

void main() {
  testWidgets('DropZoneApp renders nearby discovery screen', (WidgetTester tester) async {
    await tester.pumpWidget(const DropZoneApp());
    expect(find.text('DropZone'), findsOneWidget);
    expect(find.text('Nearby Devices'), findsOneWidget);
  });
}
