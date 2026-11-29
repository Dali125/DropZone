using System.Text.Json.Serialization;

namespace DropZone.Windows.Integration;

public sealed class EndpointDto
{
    [JsonPropertyName("ip")] public string Ip { get; set; } = "";
    [JsonPropertyName("port")] public int Port { get; set; }
}

public sealed class DeviceDto
{
    [JsonPropertyName("device_id")] public string DeviceId { get; set; } = "";
    [JsonPropertyName("name")] public string Name { get; set; } = "";
    [JsonPropertyName("device_type")] public string DeviceType { get; set; } = "unknown";
    [JsonPropertyName("os")] public string Os { get; set; } = "unknown";
    [JsonPropertyName("fingerprint")] public string Fingerprint { get; set; } = "";
    [JsonPropertyName("capabilities")] public List<string> Capabilities { get; set; } = new();
    [JsonPropertyName("endpoints")] public List<EndpointDto> Endpoints { get; set; } = new();
    [JsonPropertyName("sources")] public List<string> Sources { get; set; } = new();
    [JsonPropertyName("state")] public string State { get; set; } = "DISCOVERING";
    [JsonPropertyName("ble_rssi")] public int? BleRssi { get; set; }
}

public sealed class FileMetadataDto
{
    [JsonPropertyName("file_id")] public uint FileId { get; set; }
    [JsonPropertyName("rel_path")] public string RelPath { get; set; } = "";
    [JsonPropertyName("size")] public long Size { get; set; }
    [JsonPropertyName("mime_type")] public string MimeType { get; set; } = "";
}

public sealed class ManifestDto
{
    [JsonPropertyName("transfer_id")] public string TransferId { get; set; } = "";
    [JsonPropertyName("total_bytes")] public long TotalBytes { get; set; }
    [JsonPropertyName("file_count")] public int FileCount { get; set; }
    [JsonPropertyName("files")] public List<FileMetadataDto> Files { get; set; } = new();
}

public sealed class TransferDto
{
    [JsonPropertyName("transfer_id")] public string TransferId { get; set; } = "";
    [JsonPropertyName("direction")] public string Direction { get; set; } = "send";
    [JsonPropertyName("peer_device_id")] public string PeerDeviceId { get; set; } = "";
    [JsonPropertyName("peer_name")] public string PeerName { get; set; } = "";
    [JsonPropertyName("peer_os")] public string PeerOs { get; set; } = "";
    [JsonPropertyName("peer_fingerprint")] public string PeerFingerprint { get; set; } = "";
    [JsonPropertyName("state")] public string State { get; set; } = "";
    [JsonPropertyName("error_code")] public string? ErrorCode { get; set; }
    [JsonPropertyName("error_message")] public string? ErrorMessage { get; set; }
    [JsonPropertyName("manifest")] public ManifestDto Manifest { get; set; } = new();
    [JsonPropertyName("bytes_transferred")] public long BytesTransferred { get; set; }
    [JsonPropertyName("updated_at")] public DateTime UpdatedAt { get; set; }
}

public sealed class ProgressDto
{
    [JsonPropertyName("transfer_id")] public string TransferId { get; set; } = "";
    [JsonPropertyName("bytes_transferred")] public long BytesTransferred { get; set; }
    [JsonPropertyName("total_bytes")] public long TotalBytes { get; set; }
    [JsonPropertyName("speed_bytes_per_sec")] public long SpeedBytesPerSec { get; set; }
    [JsonPropertyName("eta_seconds")] public long EtaSeconds { get; set; }
    [JsonPropertyName("current_file")] public string CurrentFile { get; set; } = "";
}

public sealed class IncomingSenderDto
{
    [JsonPropertyName("device_id")] public string DeviceId { get; set; } = "";
    [JsonPropertyName("name")] public string Name { get; set; } = "";
    [JsonPropertyName("device_type")] public string DeviceType { get; set; } = "";
    [JsonPropertyName("os")] public string Os { get; set; } = "";
    [JsonPropertyName("fingerprint")] public string Fingerprint { get; set; } = "";
    [JsonPropertyName("trusted")] public bool Trusted { get; set; }
}

public sealed class IncomingTransferDto
{
    [JsonPropertyName("transfer_id")] public string TransferId { get; set; } = "";
    [JsonPropertyName("sender")] public IncomingSenderDto Sender { get; set; } = new();
    [JsonPropertyName("files")] public List<FileMetadataDto> Files { get; set; } = new();
    [JsonPropertyName("total_size")] public long TotalSize { get; set; }
    [JsonPropertyName("file_count")] public int FileCount { get; set; }
}

public sealed class SettingsDto
{
    [JsonPropertyName("device_name")] public string DeviceName { get; set; } = "";
    [JsonPropertyName("visibility")] public string Visibility { get; set; } = "everyone";
    [JsonPropertyName("download_dir")] public string DownloadDir { get; set; } = "";
    [JsonPropertyName("auto_start")] public bool AutoStart { get; set; }
    [JsonPropertyName("auto_accept_trusted")] public bool AutoAcceptTrusted { get; set; }
}

public sealed class TrustedPeerDto
{
    [JsonPropertyName("device_id")] public string DeviceId { get; set; } = "";
    [JsonPropertyName("display_name")] public string DisplayName { get; set; } = "";
    [JsonPropertyName("device_type")] public string DeviceType { get; set; } = "";
    [JsonPropertyName("os")] public string Os { get; set; } = "";
    [JsonPropertyName("fingerprint")] public string Fingerprint { get; set; } = "";
    [JsonPropertyName("auto_accept")] public bool AutoAccept { get; set; }
}

public sealed class FirewallStatusDto
{
    [JsonPropertyName("rule_configured")] public bool RuleConfigured { get; set; }
    [JsonPropertyName("network_profile")] public string NetworkProfile { get; set; } = "";
    [JsonPropertyName("guidance")] public string Guidance { get; set; } = "";
}

public sealed class DaemonStatusDto
{
    [JsonPropertyName("uptime_sec")] public int UptimeSec { get; set; }
    [JsonPropertyName("discovery_active")] public bool DiscoveryActive { get; set; }
    [JsonPropertyName("active_transfers")] public int ActiveTransfers { get; set; }
    [JsonPropertyName("listen_port")] public int ListenPort { get; set; }
    [JsonPropertyName("device_id")] public string DeviceId { get; set; } = "";
    [JsonPropertyName("fingerprint")] public string Fingerprint { get; set; } = "";
    [JsonPropertyName("lan_ips")] public List<string> LanIps { get; set; } = new();
}
