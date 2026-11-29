using System.Buffers.Binary;
using System.Collections.Concurrent;
using System.Diagnostics;
using System.IO.Pipes;
using System.Security.Principal;
using System.Text;
using System.Text.Json;

namespace DropZone.Windows.Integration;

public sealed class DaemonIpcClient : IAsyncDisposable
{
    private NamedPipeClientStream? _pipe;
    private CancellationTokenSource? _readCts;
    private readonly SemaphoreSlim _writeLock = new(1, 1);
    private readonly ConcurrentDictionary<string, TaskCompletionSource<JsonElement>> _pending = new();
    private int _nextId;

    public event Action<string, JsonElement>? NotificationReceived;
    public event Action? Disconnected;

    public async Task ConnectAndEnsureDaemonAsync(CancellationToken ct = default)
    {
        var sid = WindowsIdentity.GetCurrent().User?.Value ?? throw new InvalidOperationException("Missing Windows SID");
        var pipeName = $"DropZone.Daemon.{sid}";
        var tokenPath = Path.Combine(
            Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData),
            "DropZone",
            "ipc.token");

        if (!await TryConnectOnceAsync(pipeName, tokenPath, ct))
        {
            StartDaemonProcess();
            var deadline = DateTime.UtcNow.AddSeconds(8);
            Exception? lastErr = null;
            while (DateTime.UtcNow < deadline)
            {
                await Task.Delay(250, ct);
                try
                {
                    if (await TryConnectOnceAsync(pipeName, tokenPath, ct))
                    {
                        lastErr = null;
                        break;
                    }
                }
                catch (Exception ex)
                {
                    lastErr = ex;
                }
            }
            if (_pipe == null || !_pipe.IsConnected)
            {
                throw new InvalidOperationException("Unable to connect to DropZone daemon.", lastErr);
            }
        }
    }

    private async Task<bool> TryConnectOnceAsync(string pipeName, string tokenPath, CancellationToken ct)
    {
        if (!File.Exists(tokenPath)) return false;
        var pipe = new NamedPipeClientStream(".", pipeName, PipeDirection.InOut, PipeOptions.Asynchronous);
        try
        {
            await pipe.ConnectAsync(600, ct);
        }
        catch
        {
            await pipe.DisposeAsync();
            return false;
        }

        _pipe = pipe;
        _readCts = new CancellationTokenSource();
        _ = Task.Run(() => ReadLoopAsync(_readCts.Token));

        var token = (await File.ReadAllTextAsync(tokenPath, ct)).Trim();
        await CallAsync<JsonElement>("auth.hello", new
        {
            token,
            client_name = "dropzone-winui3",
            ipc_version = 1
        }, ct);
        return true;
    }

    private static void StartDaemonProcess()
    {
        var baseDir = AppContext.BaseDirectory;
        var candidates = new[]
        {
            Path.Combine(baseDir, "dropzone-daemon.exe"),
            Path.GetFullPath(Path.Combine(baseDir, "..", "..", "..", "..", "..", "desktop", "daemon", "dropzone-daemon.exe")),
            Path.GetFullPath(Path.Combine(Environment.CurrentDirectory, "desktop", "daemon", "dropzone-daemon.exe")),
        };

        var exe = candidates.FirstOrDefault(File.Exists)
            ?? throw new FileNotFoundException("dropzone-daemon.exe not found next to UI or in desktop/daemon/");

        var workDir = Path.GetFullPath(Path.Combine(Path.GetDirectoryName(exe)!, "..", ".."));
        if (!Directory.Exists(Path.Combine(workDir, "desktop")))
        {
            workDir = Path.GetDirectoryName(exe)!;
        }

        Process.Start(new ProcessStartInfo
        {
            FileName = exe,
            WorkingDirectory = workDir,
            UseShellExecute = false,
            CreateNoWindow = true,
        });
    }

    public async Task<T> CallAsync<T>(string method, object? parameters = null, CancellationToken ct = default)
    {
        if (_pipe == null || !_pipe.IsConnected)
        {
            throw new InvalidOperationException("IPC pipe is not connected.");
        }

        var id = $"ui-{Interlocked.Increment(ref _nextId)}";
        var tcs = new TaskCompletionSource<JsonElement>(TaskCreationOptions.RunContinuationsAsynchronously);
        _pending[id] = tcs;

        using var reg = ct.Register(() =>
        {
            if (_pending.TryRemove(id, out var p)) p.TrySetCanceled(ct);
        });

        var payload = JsonSerializer.SerializeToUtf8Bytes(new
        {
            jsonrpc = "2.0",
            id,
            method,
            @params = parameters ?? new { }
        });

        var frame = new byte[4 + payload.Length];
        BinaryPrimitives.WriteInt32BigEndian(frame.AsSpan(0, 4), payload.Length);
        payload.CopyTo(frame.AsSpan(4));

        await _writeLock.WaitAsync(ct);
        try
        {
            await _pipe.WriteAsync(frame, ct);
            await _pipe.FlushAsync(ct);
        }
        finally
        {
            _writeLock.Release();
        }

        var resEl = await tcs.Task;
        return resEl.Deserialize<T>()!;
    }

    private async Task ReadLoopAsync(CancellationToken ct)
    {
        var pipe = _pipe!;
        var lenBuf = new byte[4];
        try
        {
            while (!ct.IsCancellationRequested && pipe.IsConnected)
            {
                if (!await ReadExactAsync(pipe, lenBuf, ct)) break;
                int len = BinaryPrimitives.ReadInt32BigEndian(lenBuf);
                if (len <= 0 || len > 4 * 1024 * 1024) break;

                var body = new byte[len];
                if (!await ReadExactAsync(pipe, body, ct)) break;

                using var doc = JsonDocument.Parse(body);
                var root = doc.RootElement;
                if (root.TryGetProperty("id", out var idEl) && idEl.ValueKind == JsonValueKind.String)
                {
                    var id = idEl.GetString()!;
                    if (_pending.TryRemove(id, out var tcs))
                    {
                        if (root.TryGetProperty("error", out var errEl) && errEl.ValueKind == JsonValueKind.Object)
                        {
                            var msg = errEl.TryGetProperty("message", out var m) ? m.GetString() : "IPC error";
                            tcs.TrySetException(new InvalidOperationException(msg));
                        }
                        else if (root.TryGetProperty("result", out var resEl))
                        {
                            tcs.TrySetResult(resEl.Clone());
                        }
                        else
                        {
                            tcs.TrySetResult(JsonDocument.Parse("{}").RootElement);
                        }
                    }
                }
                else if (root.TryGetProperty("method", out var mEl) && mEl.ValueKind == JsonValueKind.String)
                {
                    var method = mEl.GetString()!;
                    var p = root.TryGetProperty("params", out var pEl) ? pEl.Clone() : JsonDocument.Parse("{}").RootElement;
                    NotificationReceived?.Invoke(method, p);
                }
            }
        }
        catch { }
        finally
        {
            foreach (var kv in _pending)
            {
                if (_pending.TryRemove(kv.Key, out var tcs))
                {
                    tcs.TrySetException(new IOException("IPC connection closed."));
                }
            }
            Disconnected?.Invoke();
        }
    }

    private static async Task<bool> ReadExactAsync(Stream s, byte[] buf, CancellationToken ct)
    {
        int read = 0;
        while (read < buf.Length)
        {
            int n = await s.ReadAsync(buf.AsMemory(read, buf.Length - read), ct);
            if (n <= 0) return false;
            read += n;
        }
        return true;
    }

    public async ValueTask DisposeAsync()
    {
        _readCts?.Cancel();
        if (_pipe != null)
        {
            await _pipe.DisposeAsync();
        }
        _writeLock.Dispose();
    }
}
