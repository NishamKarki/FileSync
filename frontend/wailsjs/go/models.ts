export namespace fsnotify {
	
	export class Event {
	    Name: string;
	    Op: number;
	
	    static createFrom(source: any = {}) {
	        return new Event(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.Name = source["Name"];
	        this.Op = source["Op"];
	    }
	}

}

export namespace main {
	
	export class ArchiveCheckSummary {
	    checked: number;
	    ok: number;
	    changed: number;
	    missing: number;
	
	    static createFrom(source: any = {}) {
	        return new ArchiveCheckSummary(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.checked = source["checked"];
	        this.ok = source["ok"];
	        this.changed = source["changed"];
	        this.missing = source["missing"];
	    }
	}
	export class ArchiveSettings {
	    autoDeleteDays: string;
	
	    static createFrom(source: any = {}) {
	        return new ArchiveSettings(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.autoDeleteDays = source["autoDeleteDays"];
	    }
	}
	export class ArchivedFile {
	    id: number;
	    fileName: string;
	    originalPath: string;
	    sizeBytes: number;
	    reason: string;
	    deviceId: string;
	    archivedAt: string;
	    retainUntil: string;
	    daysUntilUnlock: number;
	    canDeletePermanently: boolean;
	    status: string;
	    matchesOriginal: boolean;
	    autoDelete: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ArchivedFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.fileName = source["fileName"];
	        this.originalPath = source["originalPath"];
	        this.sizeBytes = source["sizeBytes"];
	        this.reason = source["reason"];
	        this.deviceId = source["deviceId"];
	        this.archivedAt = source["archivedAt"];
	        this.retainUntil = source["retainUntil"];
	        this.daysUntilUnlock = source["daysUntilUnlock"];
	        this.canDeletePermanently = source["canDeletePermanently"];
	        this.status = source["status"];
	        this.matchesOriginal = source["matchesOriginal"];
	        this.autoDelete = source["autoDelete"];
	    }
	}
	export class BenchmarkComparisonResult {
	    fileName: string;
	    incrementalBytes: number;
	    wholeFileBytes: number;
	    bytesSavedPercent: number;
	    incrementalMs: number;
	    wholeFileMs: number;
	    chunksSent: number;
	    totalChunks: number;
	
	    static createFrom(source: any = {}) {
	        return new BenchmarkComparisonResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.fileName = source["fileName"];
	        this.incrementalBytes = source["incrementalBytes"];
	        this.wholeFileBytes = source["wholeFileBytes"];
	        this.bytesSavedPercent = source["bytesSavedPercent"];
	        this.incrementalMs = source["incrementalMs"];
	        this.wholeFileMs = source["wholeFileMs"];
	        this.chunksSent = source["chunksSent"];
	        this.totalChunks = source["totalChunks"];
	    }
	}
	export class Chunk {
	    Index: number;
	    Data: number[];
	    Hash: string;
	
	    static createFrom(source: any = {}) {
	        return new Chunk(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.Index = source["Index"];
	        this.Data = source["Data"];
	        this.Hash = source["Hash"];
	    }
	}
	export class VersionDetails {
	    sizeBytes: number;
	    modifiedAt: string;
	    sha256: string;
	    preview: string;
	    found: boolean;
	
	    static createFrom(source: any = {}) {
	        return new VersionDetails(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.sizeBytes = source["sizeBytes"];
	        this.modifiedAt = source["modifiedAt"];
	        this.sha256 = source["sha256"];
	        this.preview = source["preview"];
	        this.found = source["found"];
	    }
	}
	export class ConflictDetails {
	    mine: VersionDetails;
	    other: VersionDetails;
	    senderDeviceName: string;
	
	    static createFrom(source: any = {}) {
	        return new ConflictDetails(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mine = this.convertValues(source["mine"], VersionDetails);
	        this.other = this.convertValues(source["other"], VersionDetails);
	        this.senderDeviceName = source["senderDeviceName"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ConflictRecord {
	    id: number;
	    fileId: string;
	    localHash: string;
	    incomingHash: string;
	    baseHash: string;
	    senderDeviceId: string;
	    conflictCopy: string;
	    detectedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new ConflictRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.fileId = source["fileId"];
	        this.localHash = source["localHash"];
	        this.incomingHash = source["incomingHash"];
	        this.baseHash = source["baseHash"];
	        this.senderDeviceId = source["senderDeviceId"];
	        this.conflictCopy = source["conflictCopy"];
	        this.detectedAt = source["detectedAt"];
	    }
	}
	export class SavedVersion {
	    owner: string;
	    path: string;
	
	    static createFrom(source: any = {}) {
	        return new SavedVersion(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.owner = source["owner"];
	        this.path = source["path"];
	    }
	}
	export class ConflictResolution {
	    fileId: string;
	    message: string;
	    saved: SavedVersion[];
	
	    static createFrom(source: any = {}) {
	        return new ConflictResolution(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.fileId = source["fileId"];
	        this.message = source["message"];
	        this.saved = this.convertValues(source["saved"], SavedVersion);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DesktopPreferences {
	    notificationsEnabled: boolean;
	    closeToTray: boolean;
	
	    static createFrom(source: any = {}) {
	        return new DesktopPreferences(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.notificationsEnabled = source["notificationsEnabled"];
	        this.closeToTray = source["closeToTray"];
	    }
	}
	export class FileImportResult {
	    names: string[];
	    errors: string[];
	
	    static createFrom(source: any = {}) {
	        return new FileImportResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.names = source["names"];
	        this.errors = source["errors"];
	    }
	}
	export class FileIntegrityDetails {
	    fileName: string;
	    sha256: string;
	    syncState: string;
	    chunkSize: number;
	    totalChunks: number;
	    verifiedChunks: number;
	    lastSyncedAt: string;
	    lastBytesSavedPercent: number;
	
	    static createFrom(source: any = {}) {
	        return new FileIntegrityDetails(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.fileName = source["fileName"];
	        this.sha256 = source["sha256"];
	        this.syncState = source["syncState"];
	        this.chunkSize = source["chunkSize"];
	        this.totalChunks = source["totalChunks"];
	        this.verifiedChunks = source["verifiedChunks"];
	        this.lastSyncedAt = source["lastSyncedAt"];
	        this.lastBytesSavedPercent = source["lastBytesSavedPercent"];
	    }
	}
	export class PeerChunkAvailability {
	    chunkIndex: number;
	    chunkHash: string;
	    devices: network.Device[];
	
	    static createFrom(source: any = {}) {
	        return new PeerChunkAvailability(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.chunkIndex = source["chunkIndex"];
	        this.chunkHash = source["chunkHash"];
	        this.devices = this.convertValues(source["devices"], network.Device);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class PeerDiagnosticResult {
	    reachable: boolean;
	    latencyMs: number;
	    deviceId: string;
	    deviceName: string;
	    certificateValid: boolean;
	    errorDetail?: string;
	
	    static createFrom(source: any = {}) {
	        return new PeerDiagnosticResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.reachable = source["reachable"];
	        this.latencyMs = source["latencyMs"];
	        this.deviceId = source["deviceId"];
	        this.deviceName = source["deviceName"];
	        this.certificateValid = source["certificateValid"];
	        this.errorDetail = source["errorDetail"];
	    }
	}
	export class PeerRecoveryChunk {
	    chunkIndex: number;
	    peerName: string;
	    peerId: string;
	
	    static createFrom(source: any = {}) {
	        return new PeerRecoveryChunk(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.chunkIndex = source["chunkIndex"];
	        this.peerName = source["peerName"];
	        this.peerId = source["peerId"];
	    }
	}
	export class PeerRecoveryResult {
	    fileName: string;
	    recoveredChunks: number;
	    suppliedBy: PeerRecoveryChunk[];
	    reconstructed: boolean;
	
	    static createFrom(source: any = {}) {
	        return new PeerRecoveryResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.fileName = source["fileName"];
	        this.recoveredChunks = source["recoveredChunks"];
	        this.suppliedBy = this.convertValues(source["suppliedBy"], PeerRecoveryChunk);
	        this.reconstructed = source["reconstructed"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class StorageHealth {
	    syncedFilesPath: string;
	    chunkCachePath: string;
	    reconstructedFilesPath: string;
	    performanceLogsPath: string;
	    syncedFilesBytes: number;
	    chunkCacheBytes: number;
	    performanceLogBytes: number;
	    staleTransferFolders: number;
	
	    static createFrom(source: any = {}) {
	        return new StorageHealth(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.syncedFilesPath = source["syncedFilesPath"];
	        this.chunkCachePath = source["chunkCachePath"];
	        this.reconstructedFilesPath = source["reconstructedFilesPath"];
	        this.performanceLogsPath = source["performanceLogsPath"];
	        this.syncedFilesBytes = source["syncedFilesBytes"];
	        this.chunkCacheBytes = source["chunkCacheBytes"];
	        this.performanceLogBytes = source["performanceLogBytes"];
	        this.staleTransferFolders = source["staleTransferFolders"];
	    }
	}
	export class SyncPreferences {
	    chunkSizeBytes: number;
	    retryAttempts: number;
	    autoSync: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SyncPreferences(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.chunkSizeBytes = source["chunkSizeBytes"];
	        this.retryAttempts = source["retryAttempts"];
	        this.autoSync = source["autoSync"];
	    }
	}
	export class SyncResult {
	    keepLocal?: boolean;
	    baseUpdated: boolean;
	    totalChunks: number;
	    chunksSent: number;
	    chunkBytesSent: number;
	    conflictFile?: string;
	
	    static createFrom(source: any = {}) {
	        return new SyncResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.keepLocal = source["keepLocal"];
	        this.baseUpdated = source["baseUpdated"];
	        this.totalChunks = source["totalChunks"];
	        this.chunksSent = source["chunksSent"];
	        this.chunkBytesSent = source["chunkBytesSent"];
	        this.conflictFile = source["conflictFile"];
	    }
	}
	export class SyncedFile {
	    name: string;
	    size: number;
	    modified: string;
	
	    static createFrom(source: any = {}) {
	        return new SyncedFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.size = source["size"];
	        this.modified = source["modified"];
	    }
	}
	export class TransferHistoryEntry {
	    timestamp: string;
	    fileName: string;
	    targetDeviceName: string;
	    targetAddress: string;
	    mode: string;
	    outcome: string;
	    totalChunks: number;
	    chunksSent: number;
	    chunkBytesSent: number;
	    errorMessage?: string;
	
	    static createFrom(source: any = {}) {
	        return new TransferHistoryEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.timestamp = source["timestamp"];
	        this.fileName = source["fileName"];
	        this.targetDeviceName = source["targetDeviceName"];
	        this.targetAddress = source["targetAddress"];
	        this.mode = source["mode"];
	        this.outcome = source["outcome"];
	        this.totalChunks = source["totalChunks"];
	        this.chunksSent = source["chunksSent"];
	        this.chunkBytesSent = source["chunkBytesSent"];
	        this.errorMessage = source["errorMessage"];
	    }
	}

}

export namespace network {
	
	export class Device {
	    id: string;
	    coordinatorId?: string;
	    caFingerprint?: string;
	    name: string;
	    ip: string;
	    port: number;
	    online: boolean;
	    lastSeen: string;
	    coordinator: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Device(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.coordinatorId = source["coordinatorId"];
	        this.caFingerprint = source["caFingerprint"];
	        this.name = source["name"];
	        this.ip = source["ip"];
	        this.port = source["port"];
	        this.online = source["online"];
	        this.lastSeen = source["lastSeen"];
	        this.coordinator = source["coordinator"];
	    }
	}
	export class PairingStatus {
	    active: boolean;
	    code?: string;
	    expiresAt?: string;
	
	    static createFrom(source: any = {}) {
	        return new PairingStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.active = source["active"];
	        this.code = source["code"];
	        this.expiresAt = source["expiresAt"];
	    }
	}
	export class RegistrationStatus {
	    deviceId: string;
	    deviceName: string;
	    localAddress: string;
	    coordinator: boolean;
	    coordinatorAddress: string;
	    configured: boolean;
	    registered: boolean;
	    state: string;
	    retryInSeconds: number;
	    pairingAttemptsRemaining: number;
	    pairingBlockedUntil?: string;
	    lastError: string;
	
	    static createFrom(source: any = {}) {
	        return new RegistrationStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.deviceId = source["deviceId"];
	        this.deviceName = source["deviceName"];
	        this.localAddress = source["localAddress"];
	        this.coordinator = source["coordinator"];
	        this.coordinatorAddress = source["coordinatorAddress"];
	        this.configured = source["configured"];
	        this.registered = source["registered"];
	        this.state = source["state"];
	        this.retryInSeconds = source["retryInSeconds"];
	        this.pairingAttemptsRemaining = source["pairingAttemptsRemaining"];
	        this.pairingBlockedUntil = source["pairingBlockedUntil"];
	        this.lastError = source["lastError"];
	    }
	}

}

