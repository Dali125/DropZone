using System.Text;
using System.Text.Json;
using Windows.Devices.Bluetooth;
using Windows.Devices.Bluetooth.Advertisement;
using Windows.Devices.Bluetooth.GenericAttributeProfile;
using Windows.Storage.Streams;

namespace DropZone.BleHelper;

internal static class Program
{
    private static readonly Guid ServiceUuid = Guid.Parse("7d2f0001-8c4b-4f3a-9e12-6b7a8c9d0e10");
    private static readonly Guid DeviceInfoCharUuid = Guid.Parse("7d2f0002-8c4b-4f3a-9e12-6b7a8c9d0e10");
    private const ushort CompanyIdDev = 0xFFFF;
    private static readonly object StdoutLock = new();

    public static async Task<int> Main(string[] args)
    {
        var opts = ParseArgs(args);
        if (!opts.TryGetValue("payload", out var payloadHex) || payloadHex.Length != 12)
        {
            Emit(new { type = "error", message = "missing or invalid --payload (expected 12 hex chars)" });
            return 2;
        }

        byte[] payloadBytes = Convert.FromHexString(payloadHex);
        string deviceId = opts.GetValueOrDefault("id", "");
        string deviceName = opts.GetValueOrDefault("name", Environment.MachineName);
        int port = int.TryParse(opts.GetValueOrDefault("port", "53319"), out var p) ? p : 53319;
        string[] ips = opts.GetValueOrDefault("ips", "").Split(',', StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries);

        var cts = new CancellationTokenSource();
        Console.CancelKeyPress += (_, e) =>
        {
            e.Cancel = true;
            cts.Cancel();
        };

        // Monitor stdin EOF so parent Go process exit cleanly stops BLE helper.
        _ = Task.Run(async () =>
        {
            try
            {
                while (await Console.In.ReadLineAsync() != null) { }
            }
            catch { }
            cts.Cancel();
        });

        GattServiceProvider? gattProvider = null;
        BluetoothLEAdvertisementPublisher? publisher = null;
        BluetoothLEAdvertisementWatcher? watcher = null;

        try
        {
            // 1. Optional GATT DeviceInfo service for environments where mDNS is filtered.
            var gattResult = await GattServiceProvider.CreateAsync(ServiceUuid);
            if (gattResult.Error == BluetoothError.Success && gattResult.ServiceProvider != null)
            {
                gattProvider = gattResult.ServiceProvider;
                var charParams = new GattLocalCharacteristicParameters
                {
                    CharacteristicProperties = GattCharacteristicProperties.Read,
                    ReadProtectionLevel = GattProtectionLevel.Plain,
                };
                var charResult = await gattProvider.Service.CreateCharacteristicAsync(DeviceInfoCharUuid, charParams);
                if (charResult.Error == BluetoothError.Success && charResult.Characteristic != null)
                {
                    var infoJson = JsonSerializer.Serialize(new
                    {
                        v = 1,
                        id = deviceId,
                        name = deviceName,
                        port,
                        ips,
                        caps = new[] { "tcp_v1" }
                    });
                    byte[] infoBytes = Encoding.UTF8.GetBytes(infoJson);
                    charResult.Characteristic.ReadRequested += (sender, reqArgs) =>
                    {
                        var deferral = reqArgs.GetDeferral();
                        _ = HandleGattReadAsync(reqArgs, infoBytes, deferral);
                    };
                }
                gattProvider.StartAdvertising(new GattServiceProviderAdvertisingParameters
                {
                    IsConnectable = true,
                    IsDiscoverable = true // Lets Windows advertise our 128-bit GATT Service UUID
                });
                Emit(new { type = "status", subsystem = "gatt", state = "started" });
            }
            else
            {
                Emit(new { type = "status", subsystem = "gatt", state = "unavailable", error = gattResult.Error.ToString() });
            }

            // 2. WinRT ManufacturerData publisher (WinRT blocks setting ServiceUuids directly on Publisher;
            //    GattServiceProvider above advertises ServiceUuid, while Publisher broadcasts the 6-byte DropZone payload).
            publisher = new BluetoothLEAdvertisementPublisher();
            var writer = new DataWriter();
            writer.WriteBytes(payloadBytes);
            publisher.Advertisement.ManufacturerData.Add(
                new BluetoothLEManufacturerData(CompanyIdDev, writer.DetachBuffer()));

            publisher.StatusChanged += (_, ev) =>
            {
                Emit(new
                {
                    type = "status",
                    subsystem = "publisher",
                    state = ev.Status.ToString(),
                    error = ev.Error.ToString()
                });
            };
            publisher.Start();

            // 3. BLE scanner filtered by DropZone CompanyID (0xFFFF) OR Service UUID.
            watcher = new BluetoothLEAdvertisementWatcher
            {
                ScanningMode = BluetoothLEScanningMode.Active
            };
            watcher.AdvertisementFilter.Advertisement.ManufacturerData.Add(
                new BluetoothLEManufacturerData(CompanyIdDev, new DataWriter().DetachBuffer()));
            watcher.Received += (_, ev) =>
            {
                foreach (var mfg in ev.Advertisement.ManufacturerData)
                {
                    if (mfg.CompanyId != CompanyIdDev) continue;
                    using var reader = DataReader.FromBuffer(mfg.Data);
                    byte[] raw = new byte[reader.UnconsumedBufferLength];
                    reader.ReadBytes(raw);
                    if (raw.Length < 6) continue;

                    Emit(new
                    {
                        type = "sighting",
                        addr = FormatBluetoothAddress(ev.BluetoothAddress),
                        rssi = ev.RawSignalStrengthInDBm,
                        payload_hex = Convert.ToHexString(raw).ToLowerInvariant()
                    });
                }
            };
            watcher.Stopped += (_, ev) =>
            {
                Emit(new
                {
                    type = "status",
                    subsystem = "watcher",
                    state = "stopped",
                    error = ev.Error.ToString()
                });
            };
            watcher.Start();
            Emit(new { type = "status", subsystem = "watcher", state = "started" });

            await Task.Delay(Timeout.Infinite, cts.Token);
        }
        catch (OperationCanceledException)
        {
        }
        catch (Exception ex)
        {
            Emit(new { type = "error", message = ex.Message });
            return 1;
        }
        finally
        {
            try { watcher?.Stop(); } catch { }
            try { publisher?.Stop(); } catch { }
            try { gattProvider?.StopAdvertising(); } catch { }
        }

        return 0;
    }

    private static async Task HandleGattReadAsync(
        GattReadRequestedEventArgs reqArgs,
        byte[] payload,
        Windows.Foundation.Deferral deferral)
    {
        try
        {
            var req = await reqArgs.GetRequestAsync();
            if (req == null) return;
            var writer = new DataWriter();
            int offset = (int)Math.Min(req.Offset, (uint)payload.Length);
            writer.WriteBytes(payload.AsSpan(offset).ToArray());
            req.RespondWithValue(writer.DetachBuffer());
        }
        finally
        {
            deferral.Complete();
        }
    }

    private static string FormatBluetoothAddress(ulong addr)
    {
        return string.Join(":", Enumerable.Range(0, 6)
            .Reverse()
            .Select(i => ((addr >> (i * 8)) & 0xFF).ToString("X2")));
    }

    private static Dictionary<string, string> ParseArgs(string[] args)
    {
        var map = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
        for (int i = 0; i + 1 < args.Length; i += 2)
        {
            if (args[i].StartsWith("--"))
            {
                map[args[i][2..]] = args[i + 1];
            }
        }
        return map;
    }

    private static void Emit(object obj)
    {
        var json = JsonSerializer.Serialize(obj);
        lock (StdoutLock)
        {
            Console.Out.WriteLine(json);
            Console.Out.Flush();
        }
    }
}
