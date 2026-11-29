using DropZone.Windows.Integration;
using Microsoft.UI;
using Microsoft.UI.Composition;
using Microsoft.UI.Text;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Hosting;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Shapes;
using System.Numerics;
using Windows.ApplicationModel.DataTransfer;
using Windows.UI;

namespace DropZone.Windows.UI;

/// <summary>
/// Spatial concentric radar control that maps nearby DropZone peers onto rings by proximity (BLE RSSI / mDNS)
/// and supports clicking or dragging files directly onto a peer node.
/// </summary>
public sealed class RadarControl : Grid
{
    private readonly Canvas _canvas;
    private readonly Border _sweepContainer;
    private readonly Border _pulseRing;
    private readonly StackPanel _emptyOverlay;
    private readonly Dictionary<string, FrameworkElement> _nodeElements = new();

    private Compositor? _compositor;
    private Visual? _sweepVisual;
    private Visual? _pulseVisual;
    private bool _scanning = true;
    private double _lastWidth = 560;
    private double _lastHeight = 360;
    private List<DeviceDto> _devices = new();

    public event Action<DeviceDto>? DeviceClicked;
    public event Action<DeviceDto, IReadOnlyList<string>>? FilesDroppedOnDevice;

    public RadarControl()
    {
        MinHeight = 340;
        CornerRadius = new CornerRadius(12);
        Background = (Brush)Application.Current.Resources["CardBackgroundFillColorDefaultBrush"];
        BorderBrush = (Brush)Application.Current.Resources["CardStrokeColorDefaultBrush"];
        BorderThickness = new Thickness(1);
        Clip = new RectangleGeometry();

        _canvas = new Canvas
        {
            HorizontalAlignment = HorizontalAlignment.Stretch,
            VerticalAlignment = VerticalAlignment.Stretch
        };

        _pulseRing = new Border
        {
            Width = 96,
            Height = 96,
            CornerRadius = new CornerRadius(48),
            BorderThickness = new Thickness(1.5),
            BorderBrush = new SolidColorBrush(Color.FromArgb(140, 59, 130, 246)),
            IsHitTestVisible = false,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center
        };

        _sweepContainer = new Border
        {
            Width = 360,
            Height = 360,
            CornerRadius = new CornerRadius(180),
            IsHitTestVisible = false,
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Center,
            Background = new LinearGradientBrush
            {
                StartPoint = new global::Windows.Foundation.Point(0.5, 0.5),
                EndPoint = new global::Windows.Foundation.Point(1.0, 0.15),
                GradientStops =
                {
                    new GradientStop { Color = Color.FromArgb(46, 37, 99, 235), Offset = 0.0 },
                    new GradientStop { Color = Color.FromArgb(12, 37, 99, 235), Offset = 0.55 },
                    new GradientStop { Color = Color.FromArgb(0, 37, 99, 235), Offset = 1.0 }
                }
            }
        };

        _emptyOverlay = new StackPanel
        {
            HorizontalAlignment = HorizontalAlignment.Center,
            VerticalAlignment = VerticalAlignment.Bottom,
            Margin = new Thickness(0, 0, 0, 18),
            IsHitTestVisible = false,
            Spacing = 2
        };
        _emptyOverlay.Children.Add(new TextBlock
        {
            Text = "Listening on Bluetooth LE & local Wi-Fi...",
            HorizontalAlignment = HorizontalAlignment.Center,
            Foreground = (Brush)Application.Current.Resources["TextFillColorSecondaryBrush"]
        });

        Children.Add(_sweepContainer);
        Children.Add(_pulseRing);
        Children.Add(_canvas);
        Children.Add(_emptyOverlay);

        Loaded += (_, _) => StartAnimations();
        SizeChanged += (_, e) =>
        {
            _lastWidth = Math.Max(300, e.NewSize.Width);
            _lastHeight = Math.Max(280, e.NewSize.Height);
            Clip = new RectangleGeometry { Rect = new global::Windows.Foundation.Rect(0, 0, _lastWidth, _lastHeight) };
            Redraw();
        };
    }

    public void SetScanning(bool scanning)
    {
        if (_scanning == scanning) return;
        _scanning = scanning;
        _sweepContainer.Visibility = scanning ? Visibility.Visible : Visibility.Collapsed;
        _pulseRing.Visibility = scanning ? Visibility.Visible : Visibility.Collapsed;
        if (scanning) StartAnimations();
    }

    public void UpdateDevices(IEnumerable<DeviceDto> devices)
    {
        _devices = devices.OrderBy(d => d.DeviceId, StringComparer.Ordinal).ToList();
        _emptyOverlay.Visibility = _devices.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        Redraw();
    }

    private void StartAnimations()
    {
        if (!_scanning || !IsLoaded) return;

        _compositor ??= ElementCompositionPreview.GetElementVisual(this).Compositor;

        _sweepVisual = ElementCompositionPreview.GetElementVisual(_sweepContainer);
        _sweepVisual.CenterPoint = new Vector3((float)(_sweepContainer.Width / 2), (float)(_sweepContainer.Height / 2), 0);
        var rotAnim = _compositor.CreateScalarKeyFrameAnimation();
        rotAnim.InsertKeyFrame(0.0f, 0.0f);
        rotAnim.InsertKeyFrame(1.0f, 360.0f, _compositor.CreateLinearEasingFunction());
        rotAnim.Duration = TimeSpan.FromSeconds(4.2);
        rotAnim.IterationBehavior = AnimationIterationBehavior.Forever;
        _sweepVisual.StartAnimation("RotationAngleInDegrees", rotAnim);

        _pulseVisual = ElementCompositionPreview.GetElementVisual(_pulseRing);
        _pulseVisual.CenterPoint = new Vector3(48, 48, 0);
        var scaleAnim = _compositor.CreateVector3KeyFrameAnimation();
        scaleAnim.InsertKeyFrame(0.0f, new Vector3(0.75f, 0.75f, 1f));
        scaleAnim.InsertKeyFrame(1.0f, new Vector3(3.6f, 3.6f, 1f));
        scaleAnim.Duration = TimeSpan.FromSeconds(2.6);
        scaleAnim.IterationBehavior = AnimationIterationBehavior.Forever;
        _pulseVisual.StartAnimation("Scale", scaleAnim);

        var opAnim = _compositor.CreateScalarKeyFrameAnimation();
        opAnim.InsertKeyFrame(0.0f, 0.55f);
        opAnim.InsertKeyFrame(0.7f, 0.18f);
        opAnim.InsertKeyFrame(1.0f, 0.0f);
        opAnim.Duration = TimeSpan.FromSeconds(2.6);
        opAnim.IterationBehavior = AnimationIterationBehavior.Forever;
        _pulseVisual.StartAnimation("Opacity", opAnim);
    }

    private void Redraw()
    {
        _canvas.Children.Clear();
        _nodeElements.Clear();

        double cx = _lastWidth / 2.0;
        double cy = _lastHeight / 2.0;
        double maxRadius = Math.Max(90.0, Math.Min(cx, cy) - 44.0);

        // 3 concentric range rings
        double[] ringFractions = { 0.38, 0.68, 0.98 };
        foreach (var frac in ringFractions)
        {
            double r = maxRadius * frac;
            var ring = new Ellipse
            {
                Width = r * 2,
                Height = r * 2,
                StrokeThickness = 1,
                Stroke = new SolidColorBrush(Color.FromArgb(34, 148, 163, 184)),
                IsHitTestVisible = false
            };
            Canvas.SetLeft(ring, cx - r);
            Canvas.SetTop(ring, cy - r);
            _canvas.Children.Add(ring);
        }

        // Crosshair subtle ticks
        var hLine = new Line
        {
            X1 = cx - maxRadius, Y1 = cy, X2 = cx + maxRadius, Y2 = cy,
            Stroke = new SolidColorBrush(Color.FromArgb(18, 148, 163, 184)),
            StrokeThickness = 1,
            IsHitTestVisible = false
        };
        var vLine = new Line
        {
            X1 = cx, Y1 = cy - maxRadius, X2 = cx, Y2 = cy + maxRadius,
            Stroke = new SolidColorBrush(Color.FromArgb(18, 148, 163, 184)),
            StrokeThickness = 1,
            IsHitTestVisible = false
        };
        _canvas.Children.Add(hLine);
        _canvas.Children.Add(vLine);

        // Center "You" beacon node
        var centerNode = new Border
        {
            Width = 54,
            Height = 54,
            CornerRadius = new CornerRadius(27),
            Background = new SolidColorBrush(Color.FromArgb(235, 37, 99, 235)),
            BorderBrush = new SolidColorBrush(Color.FromArgb(140, 191, 219, 254)),
            BorderThickness = new Thickness(2),
            Child = new FontIcon
            {
                Glyph = "\uE7F4",
                FontSize = 20,
                Foreground = new SolidColorBrush(Colors.White),
                HorizontalAlignment = HorizontalAlignment.Center,
                VerticalAlignment = VerticalAlignment.Center
            }
        };
        Canvas.SetLeft(centerNode, cx - 27);
        Canvas.SetTop(centerNode, cy - 27);
        _canvas.Children.Add(centerNode);

        if (_devices.Count == 0) return;

        // Place each discovered peer around the rings deterministically with angular spacing to avoid overlap
        int count = _devices.Count;
        for (int i = 0; i < count; i++)
        {
            var dev = _devices[i];
            double radiusFrac = ComputeRadiusFraction(dev);
            double r = Math.Max(76.0, maxRadius * radiusFrac);
            double angle = ComputeAngleRadians(dev.DeviceId, i, count);

            double nx = cx + r * Math.Cos(angle);
            double ny = cy + r * Math.Sin(angle);

            var node = BuildDeviceNode(dev);
            const double nodeWidth = 112;
            const double nodeHeight = 86;
            Canvas.SetLeft(node, Math.Clamp(nx - nodeWidth / 2, 8, Math.Max(8, _lastWidth - nodeWidth - 8)));
            Canvas.SetTop(node, Math.Clamp(ny - nodeHeight / 2, 8, Math.Max(8, _lastHeight - nodeHeight - 8)));
            _canvas.Children.Add(node);
            _nodeElements[dev.DeviceId] = node;
        }
    }

    private FrameworkElement BuildDeviceNode(DeviceDto dev)
    {
        bool lanReady = dev.Endpoints.Count > 0;
        var accent = lanReady
            ? Color.FromArgb(255, 37, 99, 235)
            : Color.FromArgb(255, 217, 119, 6);

        var glyph = dev.DeviceType switch
        {
            "phone" => "\uE8EA",
            "tablet" => "\uE70A",
            "laptop" => "\uE7F8",
            _ => "\uE7F4"
        };

        var avatar = new Border
        {
            Width = 48,
            Height = 48,
            CornerRadius = new CornerRadius(24),
            Background = (Brush)Application.Current.Resources["AcrylicBackgroundFillColorDefaultBrush"],
            BorderBrush = new SolidColorBrush(accent),
            BorderThickness = new Thickness(2),
            HorizontalAlignment = HorizontalAlignment.Center,
            Child = new FontIcon
            {
                Glyph = glyph,
                FontSize = 18,
                Foreground = new SolidColorBrush(accent),
                HorizontalAlignment = HorizontalAlignment.Center,
                VerticalAlignment = VerticalAlignment.Center
            }
        };

        var nameText = new TextBlock
        {
            Text = dev.Name,
            FontSize = 12,
            FontWeight = FontWeights.SemiBold,
            TextTrimming = TextTrimming.CharacterEllipsis,
            MaxLines = 1,
            HorizontalAlignment = HorizontalAlignment.Center
        };

        var metaText = new TextBlock
        {
            Text = string.Join("+", dev.Sources.Select(s => s == "MDNS" ? "Wi-Fi" : "BLE")),
            FontSize = 10,
            Foreground = (Brush)Application.Current.Resources["TextFillColorSecondaryBrush"],
            HorizontalAlignment = HorizontalAlignment.Center
        };

        var stack = new StackPanel
        {
            Width = 112,
            Spacing = 3,
            HorizontalAlignment = HorizontalAlignment.Center
        };
        stack.Children.Add(avatar);
        stack.Children.Add(nameText);
        stack.Children.Add(metaText);

        var container = new Border
        {
            Width = 112,
            Height = 86,
            CornerRadius = new CornerRadius(10),
            Background = new SolidColorBrush(Colors.Transparent),
            AllowDrop = true,
            Child = stack
        };

        ToolTipService.SetToolTip(container,
            $"{dev.Name} ({dev.Os.ToUpperInvariant()})\nSafety ID: {dev.Fingerprint}\nClick or drop files here to send");

        container.PointerEntered += (_, _) =>
        {
            container.Background = new SolidColorBrush(Color.FromArgb(24, 37, 99, 235));
        };
        container.PointerExited += (_, _) =>
        {
            container.Background = new SolidColorBrush(Colors.Transparent);
        };
        container.Tapped += (_, _) => DeviceClicked?.Invoke(dev);
        container.DragOver += (_, e) =>
        {
            if (e.DataView.Contains(StandardDataFormats.StorageItems))
            {
                e.AcceptedOperation = DataPackageOperation.Copy;
                container.Background = new SolidColorBrush(Color.FromArgb(44, 37, 99, 235));
            }
        };
        container.DragLeave += (_, _) =>
        {
            container.Background = new SolidColorBrush(Colors.Transparent);
        };
        container.Drop += async (_, e) =>
        {
            container.Background = new SolidColorBrush(Colors.Transparent);
            if (!e.DataView.Contains(StandardDataFormats.StorageItems)) return;
            var items = await e.DataView.GetStorageItemsAsync();
            var paths = items.Select(i => i.Path).Where(p => !string.IsNullOrEmpty(p)).ToList();
            if (paths.Count > 0)
            {
                FilesDroppedOnDevice?.Invoke(dev, paths);
            }
        };

        return container;
    }

    private static double ComputeRadiusFraction(DeviceDto dev)
    {
        if (dev.BleRssi is int rssi)
        {
            // -40 dBm (touching) -> 0.40, -90 dBm (far) -> 0.92
            double norm = Math.Clamp((-rssi - 40.0) / 50.0, 0.0, 1.0);
            return 0.40 + norm * 0.52;
        }
        return dev.Endpoints.Count > 0 ? 0.64 : 0.88;
    }

    private static double ComputeAngleRadians(string deviceId, int index, int count)
    {
        unchecked
        {
            uint h = 2166136261;
            foreach (char c in deviceId)
            {
                h ^= c;
                h *= 16777619;
            }
            double baseOffset = (h % 360) * (Math.PI / 180.0);
            return (index * (2.0 * Math.PI / Math.Max(1, count))) + (baseOffset * 0.25) - (Math.PI / 2.0);
        }
    }
}
