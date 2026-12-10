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
	    preview: string;
	    found: boolean;
	
	    static createFrom(source: any = {}) {
	        return new VersionDetails(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.sizeBytes = source["sizeBytes"];
	        this.modifiedAt = source["modifiedAt"];
	        this.preview = source["preview"];
	        this.found = source["found"];
	    }
	}
	export class ConflictDetails {
	    mine: VersionDetails;
	    other: VersionDetails;
	
	    static createFrom(source: any = {}) {
	        return new ConflictDetails(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mine = this.convertValues(source["mine"], VersionDetails);
	        this.other = this.convertValues(source["other"], VersionDetails);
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
	export class ConflictMetricRecord {
	    time: string;
	    file: string;
	    fileSizeBytes: number;
	    decision: string;
	    detectionMs: number;
	
	    static createFrom(source: any = {}) {
	        return new ConflictMetricRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.time = source["time"];
	        this.file = source["file"];
	        this.fileSizeBytes = source["fileSizeBytes"];
	        this.decision = source["decision"];
	        this.detectionMs = source["detectionMs"];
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
	export class ReceiveMetricRecord {
	    time: string;
	    file: string;
	    mode: string;
	    fileSizeBytes: number;
	    chunkSizeBytes: number;
	    totalChunks: number;
	    chunksReceived: number;
	    bytesReceived: number;
	
	    static createFrom(source: any = {}) {
	        return new ReceiveMetricRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.time = source["time"];
	        this.file = source["file"];
	        this.mode = source["mode"];
	        this.fileSizeBytes = source["fileSizeBytes"];
	        this.chunkSizeBytes = source["chunkSizeBytes"];
	        this.totalChunks = source["totalChunks"];
	        this.chunksReceived = source["chunksReceived"];
	        this.bytesReceived = source["bytesReceived"];
	    }
	}
	
	export class SyncMetricRecord {
	    time: string;
	    file: string;
	    mode: string;
	    fileSizeBytes: number;
	    chunkSizeBytes: number;
	    totalChunks: number;
	    chunksSent: number;
	    chunkBytesSent: number;
	    metadataBytes: number;
	    totalBytesSent: number;
	    prepareMs: number;
	    transferMs: number;
	    totalMs: number;
	    cpuMs: number;
	    chunkStorageBytes: number;
	    outcome: string;
	
	    static createFrom(source: any = {}) {
	        return new SyncMetricRecord(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.time = source["time"];
	        this.file = source["file"];
	        this.mode = source["mode"];
	        this.fileSizeBytes = source["fileSizeBytes"];
	        this.chunkSizeBytes = source["chunkSizeBytes"];
	        this.totalChunks = source["totalChunks"];
	        this.chunksSent = source["chunksSent"];
	        this.chunkBytesSent = source["chunkBytesSent"];
	        this.metadataBytes = source["metadataBytes"];
	        this.totalBytesSent = source["totalBytesSent"];
	        this.prepareMs = source["prepareMs"];
	        this.transferMs = source["transferMs"];
	        this.totalMs = source["totalMs"];
	        this.cpuMs = source["cpuMs"];
	        this.chunkStorageBytes = source["chunkStorageBytes"];
	        this.outcome = source["outcome"];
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
	    isDir: boolean;
	    lastSyncChunkSize: number;
	
	    static createFrom(source: any = {}) {
	        return new SyncedFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.size = source["size"];
	        this.modified = source["modified"];
	        this.isDir = source["isDir"];
	        this.lastSyncChunkSize = source["lastSyncChunkSize"];
	    }
	}
	
	export class WorkspaceFolderInfo {
	    key: string;
	    label: string;
	    path: string;
	    sizeBytes: number;
	
	    static createFrom(source: any = {}) {
	        return new WorkspaceFolderInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.label = source["label"];
	        this.path = source["path"];
	        this.sizeBytes = source["sizeBytes"];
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
	    discoverable: boolean;
	    pairingMinutes: number;
	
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
	        this.discoverable = source["discoverable"];
	        this.pairingMinutes = source["pairingMinutes"];
	    }
	}

}

