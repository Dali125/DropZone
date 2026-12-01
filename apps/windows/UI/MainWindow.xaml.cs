using DropZone.Windows.Integration;
using Microsoft.UI;
using Microsoft.UI.Windowing;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using System.Diagnostics;
using System.Text.Json;
using Windows.ApplicationModel.DataTransfer;
using Windows.Storage;
using Windows.Storage.Pickers;
using WinRT.Interop;

namespace DropZone.Windows.UI;

public sealed partial class MainWindow : Window
{
    private readonly DaemonIpcClient _ipc = new();
    private readonly TrayIconManager _tray;
    private readonly List<string> _stagedPaths = new();
    private readonly Dictionary<string, DeviceDto> _devices = new();
    private readonly Dictionary<string, TransferDto> _transfers = new();
    private readonly Dictionary<string, ProgressDto> _progress = new();
    private readonly Dictionary<string, (Border Card, ProgressBar Bar, TextBlock SpeedText)> _activeCardRefs = new();

    private SettingsDto _settings = new();
    private DaemonStatusDto _daemonStatus = new();
    private bool _loadingSettings;
    private bool _explicitQuit;
    private bool _approvalDialogOpen;
    private bool _isFullscreen;
    private AppWindow? _appWindow;
    private readonly Queue<IncomingTransferDto> _approvalQueue = new();

    public MainWindow()
    {
        InitializeComponent();
        ExtendsContentIntoTitleBar = true;
        SetTitleBar(AppTitleBar);

        var hwnd = WindowNative.GetWindowHandle(this);
        var winId = Win32Interop.GetWindowIdFromWindow(hwnd);
        var appWin = AppWindow.GetFromWindowId(winId);
        _appWindow = appWin;
        appWin.Resize(new global::Windows.Graphics.SizeInt32(1020, 700));
        appWin.Closing += (_, args) =>
        {
            if (!_explicitQuit)
            {
                args.Cancel = true;
                appWin.Hide();
            }
        };

        _tray = new TrayIconManager(
            onOpen: () => DispatcherQueue.TryEnqueue(() =>
            {
                appWin.Show();
                Activate();
            }),
            onQuit: () => DispatcherQueue.TryEnqueue(() => _ = QuitEverythingAsync())
        );
        _tray.Start();

        RadarView.DeviceClicked += dev => _ = SendToDeviceAsync(dev);
        RadarView.FilesDroppedOnDevice += (dev, paths) => _ = SendExplicitPathsAsync(dev, paths);

        _ipc.NotificationReceived += OnIpcNotification;

        _ = InitializeAsync();
    }

    private async Task InitializeAsync()
    {
        try
        {
            await _ipc.ConnectAndEnsureDaemonAsync();
            await RefreshAllStateAsync();
        }
        catch (Exception ex)
        {
            ShowError($"Unable to start background service: {ex.Message}", InfoBarSeverity.Error);
        }
    }

    private async Task RefreshAllStateAsync()
    {
        _daemonStatus = await _ipc.CallAsync<DaemonStatusDto>("daemon.status");
        _settings = await _ipc.CallAsync<SettingsDto>("settings.get");
        var devList = await _ipc.CallAsync<List<DeviceDto>>("devices.list");
        var txList = await _ipc.CallAsync<List<TransferDto>>("transfer.list", new { include_completed = true });
        var trustList = await _ipc.CallAsync<List<TrustedPeerDto>>("trust.list");
        var fw = await _ipc.CallAsync<FirewallStatusDto>("firewall.status");

        TitleIdentityText.Text = $"• {_settings.DeviceName} • Safety ID {_daemonStatus.Fingerprint}";
        RadarView.SetScanning(_daemonStatus.DiscoveryActive);
        SettingsFingerprintText.Text = $"Safety Fingerprint: {_daemonStatus.Fingerprint}";

        UpdateFirewallBanner(fw);
        PopulateSettingsControls();

        _devices.Clear();
        foreach (var d in devList) _devices[d.DeviceId] = d;
        RenderDevices();

        _transfers.Clear();
        foreach (var t in txList) _transfers[t.TransferId] = t;
        RenderTransfersAndHistory();
        RenderTrustedPeers(trustList);
    }

    private void UpdateFirewallBanner(FirewallStatusDto fw)
    {
        SettingsFirewallText.Text = fw.Guidance;
        if (!fw.RuleConfigured || string.Equals(fw.NetworkProfile, "Public", StringComparison.OrdinalIgnoreCase))
        {
            FirewallInfoBar.Message = fw.Guidance;
            FirewallInfoBar.IsOpen = true;
        }
        else
        {
            FirewallInfoBar.IsOpen = false;
        }
    }

    private void PopulateSettingsControls()
    {
        _loadingSettings = true;
        try
        {
            DeviceNameBox.Text = _settings.DeviceName;
            DownloadDirBox.Text = _settings.DownloadDir;
            AutoStartToggle.IsOn = _settings.AutoStart;
            AutoAcceptToggle.IsOn = _settings.AutoAcceptTrusted;
            foreach (ComboBoxItem item in VisibilityCombo.Items)
            {
                if (string.Equals(item.Tag?.ToString(), _settings.Visibility, StringComparison.OrdinalIgnoreCase))
                {
                    VisibilityCombo.SelectedItem = item;
                    break;
                }
            }
        }
        finally
        {
            _loadingSettings = false;
        }
    }

    private void OnIpcNotification(string method, JsonElement p)
    {
        DispatcherQueue.TryEnqueue(() =>
        {
            switch (method)
            {
                case "device.discovered":
                case "device.updated":
                    var dev = p.Deserialize<DeviceDto>();
                    if (dev != null)
                    {
                        _devices[dev.DeviceId] = dev;
                        RenderDevices();
                    }
                    break;
                case "device.lost":
                    if (p.TryGetProperty("device_id", out var idEl) && idEl.GetString() is string lostId)
                    {
                        _devices.Remove(lostId);
                        RenderDevices();
                    }
                    break;
                case "transfer.incoming":
                    var inc = p.Deserialize<IncomingTransferDto>();
                    if (inc != null)
                    {
                        _approvalQueue.Enqueue(inc);
                        _ = ProcessApprovalQueueAsync();
                    }
                    break;
                case "transfer.progress":
                    var prog = p.Deserialize<ProgressDto>();
                    if (prog != null)
                    {
                        _progress[prog.TransferId] = prog;
                        UpdateTransferProgressInPlace(prog);
                    }
                    break;
                case "transfer.state_changed":
                    if (p.TryGetProperty("transfer", out var txEl))
                    {
                        var tx = txEl.Deserialize<TransferDto>();
                        if (tx != null)
                        {
                            _transfers[tx.TransferId] = tx;
                            RenderTransfersAndHistory();
                        }
                    }
                    if (p.TryGetProperty("user_message", out var msgEl) &&
                        p.TryGetProperty("state", out var stEl) &&
                        stEl.GetString() == "failed" &&
                        !string.IsNullOrWhiteSpace(msgEl.GetString()))
                    {
                        ShowError(msgEl.GetString()!, InfoBarSeverity.Error);
                    }
                    break;
            }
        });
    }

    private async Task ProcessApprovalQueueAsync()
    {
        if (_approvalDialogOpen || _approvalQueue.Count == 0) return;
        _approvalDialogOpen = true;
        try
        {
            while (_approvalQueue.Count > 0)
            {
                var inc = _approvalQueue.Dequeue();
                var hwnd = WindowNative.GetWindowHandle(this);
                var appWin = AppWindow.GetFromWindowId(Win32Interop.GetWindowIdFromWindow(hwnd));
                appWin.Show();
                Activate();

                var fileLines = string.Join("\n", inc.Files.Take(8).Select(f => $"• {f.RelPath} ({FormatBytes(f.Size)})"));
                if (inc.Files.Count > 8) fileLines += $"\n...and {inc.Files.Count - 8} more file(s)";

                var trustBox = new CheckBox { Content = $"Trust {inc.Sender.Name} for future connections" };
                var panel = new StackPanel { Spacing = 10 };
                panel.Children.Add(new TextBlock
                {
                    Text = $"{inc.Sender.Name} ({inc.Sender.Os.ToUpperInvariant()} {inc.Sender.DeviceType}) wants to send {inc.FileCount} file(s) ({FormatBytes(inc.TotalSize)}).",
                    TextWrapping = TextWrapping.Wrap
                });
                panel.Children.Add(new TextBlock
                {
                    Text = $"Safety Fingerprint: {inc.Sender.Fingerprint}",
                    FontWeight = Microsoft.UI.Text.FontWeights.SemiBold
                });
                panel.Children.Add(new TextBlock
                {
                    Text = fileLines,
                    TextWrapping = TextWrapping.Wrap,
                    Foreground = (Brush)Application.Current.Resources["TextFillColorSecondaryBrush"]
                });
                if (!inc.Sender.Trusted)
                {
                    panel.Children.Add(trustBox);
                }

                var dlg = new ContentDialog
                {
                    Title = "Incoming Transfer Request",
                    Content = panel,
                    PrimaryButtonText = "Accept",
                    CloseButtonText = "Decline",
                    DefaultButton = ContentDialogButton.Primary,
                    XamlRoot = Content.XamlRoot
                };

                var result = await dlg.ShowAsync();
                if (result == ContentDialogResult.Primary)
                {
                    if (trustBox.IsChecked == true)
                    {
                        await _ipc.CallAsync<JsonElement>("trust.add", new
                        {
                            device_id = inc.Sender.DeviceId,
                            display_name = inc.Sender.Name,
                            device_type = inc.Sender.DeviceType,
                            os = inc.Sender.Os,
                            fingerprint = inc.Sender.Fingerprint,
                            auto_accept = false
                        });
                        var trustList = await _ipc.CallAsync<List<TrustedPeerDto>>("trust.list");
                        RenderTrustedPeers(trustList);
                    }
                    await _ipc.CallAsync<JsonElement>("transfer.accept", new { transfer_id = inc.TransferId });
                }
                else
                {
                    await _ipc.CallAsync<JsonElement>("transfer.reject", new { transfer_id = inc.TransferId, reason = "declined" });
                }
            }
        }
        catch { }
        finally
        {
            _approvalDialogOpen = false;
        }
    }

    private void RenderDevices()
    {
        DevicesPanel.Children.Clear();
        var list = _devices.Values.OrderBy(d => d.Name, StringComparer.OrdinalIgnoreCase).ToList();
        NoDevicesText.Visibility = list.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        RadarView.UpdateDevices(list);

        foreach (var dev in list)
        {
            var card = new Border
            {
                Background = (Brush)Application.Current.Resources["CardBackgroundFillColorDefaultBrush"],
                BorderBrush = (Brush)Application.Current.Resources["CardStrokeColorDefaultBrush"],
                BorderThickness = new Thickness(1),
                CornerRadius = new CornerRadius(8),
                Padding = new Thickness(16, 12, 16, 12)
            };

            var grid = new Grid { ColumnSpacing = 14 };
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

            var glyph = dev.DeviceType switch
            {
                "phone" => "\uE8EA",
                "tablet" => "\uE70A",
                "laptop" => "\uE7F8",
                _ => "\uE7F4"
            };
            var icon = new FontIcon { Glyph = glyph, FontSize = 22, VerticalAlignment = VerticalAlignment.Center };
            Grid.SetColumn(icon, 0);

            var info = new StackPanel { Spacing = 2, VerticalAlignment = VerticalAlignment.Center };
            info.Children.Add(new TextBlock { Text = dev.Name, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold });
            var epStr = dev.Endpoints.Count > 0 ? $"{dev.Endpoints[0].Ip}:{dev.Endpoints[0].Port}" : "BLE proximity only";
            var srcStr = string.Join(" + ", dev.Sources.Select(s => s == "MDNS" ? "Wi-Fi" : "BLE"));
            info.Children.Add(new TextBlock
            {
                Text = $"{dev.Os.ToUpperInvariant()} • {srcStr} • {epStr}" + (string.IsNullOrEmpty(dev.Fingerprint) ? "" : $" • {dev.Fingerprint}"),
                Foreground = (Brush)Application.Current.Resources["TextFillColorSecondaryBrush"]
            });
            Grid.SetColumn(info, 1);

            var sendBtn = new Button
            {
                Content = _stagedPaths.Count > 0 ? $"Send ({_stagedPaths.Count})" : "Send Files...",
                IsEnabled = dev.Endpoints.Count > 0,
                VerticalAlignment = VerticalAlignment.Center
            };
            sendBtn.Click += async (_, _) => await SendToDeviceAsync(dev);
            Grid.SetColumn(sendBtn, 2);

            grid.Children.Add(icon);
            grid.Children.Add(info);
            grid.Children.Add(sendBtn);
            card.Child = grid;
            DevicesPanel.Children.Add(card);
        }
    }

    private void RenderTransfersAndHistory()
    {
        TransfersPanel.Children.Clear();
        HistoryPanel.Children.Clear();
        _activeCardRefs.Clear();

        int activeCount = 0;
        int histCount = 0;

        foreach (var tx in _transfers.Values.OrderByDescending(t => t.UpdatedAt))
        {
            bool terminal = tx.State is "completed" or "cancelled" or "declined" or "failed";
            if (!terminal)
            {
                activeCount++;
                TransfersPanel.Children.Add(BuildActiveTransferCard(tx));
            }
            else
            {
                histCount++;
                HistoryPanel.Children.Add(BuildHistoryCard(tx));
            }
        }

        NoTransfersText.Visibility = activeCount == 0 ? Visibility.Visible : Visibility.Collapsed;
        NoHistoryText.Visibility = histCount == 0 ? Visibility.Visible : Visibility.Collapsed;
        NavTransfersItem.Content = activeCount > 0 ? $"Transfers ({activeCount})" : "Transfers";
    }

    private void UpdateTransferProgressInPlace(ProgressDto prog)
    {
        if (!_activeCardRefs.TryGetValue(prog.TransferId, out var refs))
        {
            RenderTransfersAndHistory();
            return;
        }

        long total = Math.Max(1, _transfers.TryGetValue(prog.TransferId, out var tx) ? tx.Manifest.TotalBytes : prog.TotalBytes);
        double pct = Math.Min(100.0, prog.BytesTransferred * 100.0 / total);
        string stateLabel = tx?.State ?? "transferring";
        refs.Bar.Value = pct;
        refs.SpeedText.Text = prog.SpeedBytesPerSec > 0
            ? $"{FormatBytes(prog.SpeedBytesPerSec)}/s • ETA {prog.EtaSeconds}s"
            : stateLabel;
    }

    private Border BuildActiveTransferCard(TransferDto tx)
    {
        _progress.TryGetValue(tx.TransferId, out var prog);
        long done = prog?.BytesTransferred ?? tx.BytesTransferred;
        long total = Math.Max(1, tx.Manifest.TotalBytes);
        double pct = Math.Min(100.0, done * 100.0 / total);
        string speedStr = prog is { SpeedBytesPerSec: > 0 } ? $"{FormatBytes(prog.SpeedBytesPerSec)}/s • ETA {prog.EtaSeconds}s" : tx.State;

        var stack = new StackPanel { Spacing = 8 };
        var top = new Grid();
        top.Children.Add(new TextBlock
        {
            Text = $"{(tx.Direction == "send" ? "Sending to" : "Receiving from")} {tx.PeerName} — {tx.Manifest.FileCount} file(s) ({FormatBytes(tx.Manifest.TotalBytes)})",
            FontWeight = Microsoft.UI.Text.FontWeights.SemiBold
        });
        var speedText = new TextBlock
        {
            HorizontalAlignment = HorizontalAlignment.Right,
            Text = speedStr,
            Foreground = (Brush)Application.Current.Resources["TextFillColorSecondaryBrush"]
        };
        top.Children.Add(speedText);
        stack.Children.Add(top);

        var progressBar = new ProgressBar { Value = pct, Maximum = 100 };
        stack.Children.Add(progressBar);

        var actions = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8 };
        if (tx.State == "paused" && tx.Direction == "send")
        {
            var resumeBtn = new Button { Content = "Resume" };
            resumeBtn.Click += async (_, _) => await _ipc.CallAsync<JsonElement>("transfer.resume", new { transfer_id = tx.TransferId });
            actions.Children.Add(resumeBtn);
        }
        else if (tx.State == "transferring")
        {
            var pauseBtn = new Button { Content = "Pause" };
            pauseBtn.Click += async (_, _) => await _ipc.CallAsync<JsonElement>("transfer.pause", new { transfer_id = tx.TransferId });
            actions.Children.Add(pauseBtn);
        }
        var cancelBtn = new Button { Content = "Cancel" };
        cancelBtn.Click += async (_, _) => await _ipc.CallAsync<JsonElement>("transfer.cancel", new { transfer_id = tx.TransferId });
        actions.Children.Add(cancelBtn);
        stack.Children.Add(actions);

        var card = new Border
        {
            Background = (Brush)Application.Current.Resources["CardBackgroundFillColorDefaultBrush"],
            BorderBrush = (Brush)Application.Current.Resources["CardStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(1),
            CornerRadius = new CornerRadius(8),
            Padding = new Thickness(14),
            Child = stack
        };
        _activeCardRefs[tx.TransferId] = (card, progressBar, speedText);
        return card;
    }

    private Border BuildHistoryCard(TransferDto tx)
    {
        var grid = new Grid();
        var left = new StackPanel { Spacing = 2 };
        left.Children.Add(new TextBlock
        {
            Text = $"{(tx.Direction == "send" ? "Sent to" : "Received from")} {tx.PeerName} • {tx.Manifest.FileCount} file(s) ({FormatBytes(tx.Manifest.TotalBytes)})",
            FontWeight = Microsoft.UI.Text.FontWeights.SemiBold
        });
        left.Children.Add(new TextBlock
        {
            Text = string.IsNullOrEmpty(tx.ErrorMessage) ? tx.State.ToUpperInvariant() : $"{tx.State.ToUpperInvariant()}: {tx.ErrorMessage}",
            Foreground = (Brush)Application.Current.Resources["TextFillColorSecondaryBrush"]
        });
        grid.Children.Add(left);

        return new Border
        {
            Background = (Brush)Application.Current.Resources["CardBackgroundFillColorDefaultBrush"],
            BorderBrush = (Brush)Application.Current.Resources["CardStrokeColorDefaultBrush"],
            BorderThickness = new Thickness(1),
            CornerRadius = new CornerRadius(8),
            Padding = new Thickness(14, 10, 14, 10),
            Child = grid
        };
    }

    private void RenderTrustedPeers(List<TrustedPeerDto> peers)
    {
        TrustedPanel.Children.Clear();
        NoTrustedText.Visibility = peers.Count == 0 ? Visibility.Visible : Visibility.Collapsed;

        foreach (var peer in peers)
        {
            var grid = new Grid { ColumnSpacing = 12 };
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
            grid.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });

            var info = new StackPanel { Spacing = 2 };
            info.Children.Add(new TextBlock { Text = peer.DisplayName, FontWeight = Microsoft.UI.Text.FontWeights.SemiBold });
            info.Children.Add(new TextBlock
            {
                Text = $"{peer.Os.ToUpperInvariant()} • {peer.Fingerprint}",
                Foreground = (Brush)Application.Current.Resources["TextFillColorSecondaryBrush"]
            });
            Grid.SetColumn(info, 0);

            var autoToggle = new ToggleSwitch { Header = "Auto-accept", IsOn = peer.AutoAccept };
            autoToggle.Toggled += async (_, _) =>
            {
                await _ipc.CallAsync<JsonElement>("trust.add", new
                {
                    device_id = peer.DeviceId,
                    display_name = peer.DisplayName,
                    device_type = peer.DeviceType,
                    os = peer.Os,
                    fingerprint = peer.Fingerprint,
                    auto_accept = autoToggle.IsOn
                });
            };
            Grid.SetColumn(autoToggle, 1);

            var removeBtn = new Button { Content = "Remove", VerticalAlignment = VerticalAlignment.Center };
            removeBtn.Click += async (_, _) =>
            {
                await _ipc.CallAsync<JsonElement>("trust.remove", new { device_id = peer.DeviceId });
                var list = await _ipc.CallAsync<List<TrustedPeerDto>>("trust.list");
                RenderTrustedPeers(list);
            };
            Grid.SetColumn(removeBtn, 2);

            grid.Children.Add(info);
            grid.Children.Add(autoToggle);
            grid.Children.Add(removeBtn);

            TrustedPanel.Children.Add(new Border
            {
                Background = (Brush)Application.Current.Resources["CardBackgroundFillColorDefaultBrush"],
                BorderBrush = (Brush)Application.Current.Resources["CardStrokeColorDefaultBrush"],
                BorderThickness = new Thickness(1),
                CornerRadius = new CornerRadius(8),
                Padding = new Thickness(14, 10, 14, 10),
                Child = grid
            });
        }
    }

    private async Task SendToDeviceAsync(DeviceDto dev)
    {
        if (_stagedPaths.Count == 0)
        {
            await PickFilesAsync();
        }
        if (_stagedPaths.Count == 0) return;

        var paths = _stagedPaths.ToList();
        if (await SendExplicitPathsAsync(dev, paths))
        {
            _stagedPaths.Clear();
            UpdateStagedSummary();
            RenderDevices();
        }
    }

    private async Task<bool> SendExplicitPathsAsync(DeviceDto dev, IReadOnlyList<string> paths)
    {
        if (paths.Count == 0) return false;
        try
        {
            await _ipc.CallAsync<JsonElement>("transfer.send", new
            {
                target_device_id = dev.DeviceId,
                paths = paths.ToList()
            });
            ShowError($"Starting transfer of {paths.Count} item(s) to {dev.Name}...", InfoBarSeverity.Informational);
            return true;
        }
        catch (Exception ex)
        {
            ShowError(ex.Message, InfoBarSeverity.Error);
            return false;
        }
    }

    private void UpdateStagedSummary()
    {
        if (_stagedPaths.Count == 0)
        {
            StagedSummaryText.Text = "No files staged — pick files below or select any device to choose.";
            ClearStagedBtn.Visibility = Visibility.Collapsed;
        }
        else
        {
            var names = string.Join(", ", _stagedPaths.Take(3).Select(Path.GetFileName));
            if (_stagedPaths.Count > 3) names += $" (+{_stagedPaths.Count - 3} more)";
            StagedSummaryText.Text = $"Ready to send {_stagedPaths.Count} item(s): {names}";
            ClearStagedBtn.Visibility = Visibility.Visible;
        }
    }

    private void DropTarget_DragOver(object sender, DragEventArgs e)
    {
        if (e.DataView.Contains(StandardDataFormats.StorageItems))
        {
            e.AcceptedOperation = DataPackageOperation.Copy;
        }
    }

    private async void DropTarget_Drop(object sender, DragEventArgs e)
    {
        if (!e.DataView.Contains(StandardDataFormats.StorageItems)) return;
        var items = await e.DataView.GetStorageItemsAsync();
        foreach (var item in items)
        {
            if (!string.IsNullOrEmpty(item.Path) && !_stagedPaths.Contains(item.Path))
            {
                _stagedPaths.Add(item.Path);
            }
        }
        UpdateStagedSummary();
        RenderDevices();
    }

    private async void PickFiles_Click(object sender, RoutedEventArgs e) => await PickFilesAsync();

    private async Task PickFilesAsync()
    {
        var picker = new FileOpenPicker();
        picker.FileTypeFilter.Add("*");
        InitializeWithWindow.Initialize(picker, WindowNative.GetWindowHandle(this));
        var files = await picker.PickMultipleFilesAsync();
        foreach (var f in files)
        {
            if (!string.IsNullOrEmpty(f.Path) && !_stagedPaths.Contains(f.Path))
                _stagedPaths.Add(f.Path);
        }
        UpdateStagedSummary();
        RenderDevices();
    }

    private async void PickFolder_Click(object sender, RoutedEventArgs e)
    {
        var picker = new FolderPicker();
        picker.FileTypeFilter.Add("*");
        InitializeWithWindow.Initialize(picker, WindowNative.GetWindowHandle(this));
        var folder = await picker.PickSingleFolderAsync();
        if (folder != null && !string.IsNullOrEmpty(folder.Path) && !_stagedPaths.Contains(folder.Path))
        {
            _stagedPaths.Add(folder.Path);
            UpdateStagedSummary();
            RenderDevices();
        }
    }

    private void ClearStaged_Click(object sender, RoutedEventArgs e)
    {
        _stagedPaths.Clear();
        UpdateStagedSummary();
        RenderDevices();
    }

    private async void RefreshDevices_Click(object sender, RoutedEventArgs e) => await RefreshAllStateAsync();

    private async void AllowFirewall_Click(object sender, RoutedEventArgs e)
    {
        try
        {
            var fw = await _ipc.CallAsync<FirewallStatusDto>("firewall.allow");
            UpdateFirewallBanner(fw);
        }
        catch (Exception ex)
        {
            ShowError(ex.Message, InfoBarSeverity.Warning);
        }
    }

    private void OpenDownloads_Click(object sender, RoutedEventArgs e)
    {
        if (!string.IsNullOrEmpty(_settings.DownloadDir))
        {
            Directory.CreateDirectory(_settings.DownloadDir);
            Process.Start(new ProcessStartInfo { FileName = _settings.DownloadDir, UseShellExecute = true });
        }
    }

    private async void SaveDeviceName_Click(object sender, RoutedEventArgs e)
    {
        if (string.IsNullOrWhiteSpace(DeviceNameBox.Text)) return;
        _settings = await _ipc.CallAsync<SettingsDto>("settings.update", new { device_name = DeviceNameBox.Text.Trim() });
        TitleIdentityText.Text = $"• {_settings.DeviceName} • Safety ID {_daemonStatus.Fingerprint}";
    }

    private async void VisibilityCombo_SelectionChanged(object sender, SelectionChangedEventArgs e)
    {
        if (_loadingSettings) return;
        if (VisibilityCombo.SelectedItem is ComboBoxItem item && item.Tag is string vis)
        {
            _settings = await _ipc.CallAsync<SettingsDto>("settings.update", new { visibility = vis });
        }
    }

    private async void BrowseDownloadDir_Click(object sender, RoutedEventArgs e)
    {
        var picker = new FolderPicker();
        picker.FileTypeFilter.Add("*");
        InitializeWithWindow.Initialize(picker, WindowNative.GetWindowHandle(this));
        var folder = await picker.PickSingleFolderAsync();
        if (folder != null)
        {
            _settings = await _ipc.CallAsync<SettingsDto>("settings.update", new { download_dir = folder.Path });
            DownloadDirBox.Text = _settings.DownloadDir;
        }
    }

    private async void AutoStartToggle_Toggled(object sender, RoutedEventArgs e)
    {
        if (_loadingSettings) return;
        _settings = await _ipc.CallAsync<SettingsDto>("settings.update", new { auto_start = AutoStartToggle.IsOn });
    }

    private async void AutoAcceptToggle_Toggled(object sender, RoutedEventArgs e)
    {
        if (_loadingSettings) return;
        _settings = await _ipc.CallAsync<SettingsDto>("settings.update", new { auto_accept_trusted = AutoAcceptToggle.IsOn });
    }

    private void NavView_SelectionChanged(NavigationView sender, NavigationViewSelectionChangedEventArgs args)
    {
        if (args.SelectedItem is not NavigationViewItem item) return;
        var tag = item.Tag?.ToString();
        PageNearby.Visibility = tag == "nearby" ? Visibility.Visible : Visibility.Collapsed;
        PageTransfers.Visibility = tag == "transfers" ? Visibility.Visible : Visibility.Collapsed;
        PageHistory.Visibility = tag == "history" ? Visibility.Visible : Visibility.Collapsed;
        PageTrusted.Visibility = tag == "trusted" ? Visibility.Visible : Visibility.Collapsed;
        PageSettings.Visibility = tag == "settings" ? Visibility.Visible : Visibility.Collapsed;
    }

    private void FullscreenButton_Click(object sender, RoutedEventArgs e) => ToggleFullscreen();

    private void FullscreenAccelerator_Invoked(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args)
    {
        args.Handled = true;
        ToggleFullscreen();
    }

    private void ToggleFullscreen()
    {
        var appWin = _appWindow ??= AppWindow.GetFromWindowId(
            Win32Interop.GetWindowIdFromWindow(WindowNative.GetWindowHandle(this)));

        try
        {
            if (_isFullscreen)
            {
                appWin.SetPresenter(AppWindowPresenterKind.Overlapped);
                ExtendsContentIntoTitleBar = true;
                SetTitleBar(AppTitleBar);
                _isFullscreen = false;
                FullscreenIcon.Glyph = "\uE740";
                ToolTipService.SetToolTip(FullscreenButton, "Toggle fullscreen (F11)");
            }
            else
            {
                appWin.SetPresenter(AppWindowPresenterKind.FullScreen);
                _isFullscreen = true;
                FullscreenIcon.Glyph = "\uE741";
                ToolTipService.SetToolTip(FullscreenButton, "Exit fullscreen (F11)");
            }
        }
        catch (Exception ex)
        {
            ShowError($"Could not switch fullscreen mode: {ex.Message}", InfoBarSeverity.Warning);
        }
    }

    private void QuitService_Click(object sender, RoutedEventArgs e) => _ = QuitEverythingAsync();

    private async Task QuitEverythingAsync()
    {
        _explicitQuit = true;
        try { await _ipc.CallAsync<JsonElement>("daemon.shutdown"); } catch { }
        _tray.Dispose();
        await _ipc.DisposeAsync();
        Close();
    }

    private void ShowError(string message, InfoBarSeverity severity)
    {
        GlobalErrorBar.Message = message;
        GlobalErrorBar.Severity = severity;
        GlobalErrorBar.IsOpen = true;
    }

    private static string FormatBytes(long bytes)
    {
        string[] units = { "B", "KB", "MB", "GB", "TB" };
        double val = bytes;
        int idx = 0;
        while (val >= 1024 && idx < units.Length - 1)
        {
            val /= 1024;
            idx++;
        }
        return idx == 0 ? $"{bytes} B" : $"{val:F1} {units[idx]}";
    }
}
