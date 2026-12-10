// Author: Rabindra Neupane
// Contributors: Nisham Karki (file picker, activity feed), Santosh Tripathee (conflict, archive, settings panels)

/*
 * Primary desktop shell controller for FileSync.
 * Mounts the workspace and connections layout, synchronizes peer registration
 * state, manages file/folder selection and filtering, and coordinates transfers.
 */

import {
    AddDroppedFilesToFolder,
    ArchiveSyncedFile,
    CancelActiveTransfer,
    ConfigureCoordinatorConnection,
    CreateSyncFolder,
    DeleteSyncedFolder,
    DiscoverSyncPeerDevices,
    ForgetCoordinatorRegistration,
    GetAutoSync,
    GetChunkSize,
    GetCoordinatorPairingStatus,
    GetFileSyncStatuses,
    GetRegisteredDevices,
    GetRegistrationStatus,
    ImportSelectedWorkspaceFiles,
    ImportSelectedWorkspaceFolder,
    ListSyncedFiles,
    MoveSyncedEntry,
    OpenSyncedFile,
    OpenSyncedFilesFolder,
    PullFileFromPeer,
    ReconnectToCoordinator,
    ReconstructStoredFileContents,
    RemoveRegisteredDevice,
    RenameSyncedEntry,
    SaveSyncedFileToComputer,
    SendWholeFileToPeer,
    SetAutoSync,
    SetChunkSize,
    SetCoordinatorOptions,
    SetTransferPaused,
    StartCoordinatorPairing,
    StopCoordinatorPairing,
    StopCoordinatorRegistry,
    SwitchToClientMode,
    SyncFileWithPeer,
    DisconnectFromCoordinator,
} from '../wailsjs/go/main/App';
import { EventsOn, OnFileDrop } from '../wailsjs/runtime/runtime';
import { setupArchivePanel } from './archive-panel';
import { setupConflictPanel } from './conflict-panel';
import {
    Activity,
    AlertTriangle,
    Archive,
    ArrowLeftRight,
    CheckCircle2,
    ChevronDown,
    ChevronRight,
    createLucideIcon,
    Download,
    File as FileIcon,
    Folder,
    FolderPlus,
    FolderSync,
    mountIcon,
    Network,
    Plus,
    RefreshCw,
    Search,
    Send,
    Settings,
    SlidersHorizontal,
    Trash2,
} from './icons';
import {
    appendActivityFeedEntry,
    appendSystemLog,
    type SystemLogLevel,
} from './monitoring-store';
import { setupSettingsPage } from './settings-page';
import { showConfirmDialog, showPromptDialog, showToast } from './ui-dialog';

import './main-window.css';

// Mount the application shell markup into the root container.
document.querySelector<HTMLDivElement>('#app')!.innerHTML = `
    <div class="app-shell">
        <aside class="sidebar">
            <div class="brand">
                <span id="brand-icon" class="brand-mark" aria-hidden="true"></span>
                <div class="brand-copy"><strong>FileSync</strong><span>Local P2P Sync</span></div>
            </div>
            <div class="sidebar-section-label">Workspace</div>
            <nav class="dashboard-tabs" aria-label="FileSync sections">
                <button id="sync-dashboard-tab" class="dashboard-tab active-tab" type="button" aria-controls="sync-dashboard-panel" aria-selected="true">
                    <span id="nav-sync-icon" class="nav-icon-slot"></span>
                    <span>Sync Workspace</span>
                </button>
                <button id="connections-tab" class="dashboard-tab" type="button" aria-controls="connections-panel" aria-selected="false">
                    <span id="nav-connections-icon" class="nav-icon-slot"></span>
                    <span>Connections &amp; Peers</span>
                    <span id="connection-tab-status" class="tab-status-dot" aria-hidden="true"></span>
                </button>
                <button id="conflicts-button" class="sidebar-conflicts" type="button">
                    <span id="nav-conflicts-icon" class="nav-icon-slot"></span>
                    <span>Conflicts</span>
                </button>
                <button id="archive-button" class="sidebar-action" type="button">
                    <span id="nav-archive-icon" class="nav-icon-slot"></span>
                    <span>Archive</span>
                </button>
                <button id="settings-button" class="sidebar-action" type="button">
                    <span id="nav-settings-icon" class="nav-icon-slot"></span>
                    <span>Settings</span>
                </button>
            </nav>
            <details id="live-activity-card" class="activity-card sidebar-activity-card" open>
                <summary class="activity-summary">
                    <span class="activity-title-group">
                        <span id="activity-icon" class="icon-slot-16"></span>
                        <span>Live Activity</span>
                    </span>
                    <span class="activity-pulse">Live</span>
                </summary>
                <div class="activity-body">
                    <p id="recent-activity">No recent activity</p>
                    <details id="transfer-error-details" hidden>
                        <summary>Technical details</summary>
                        <pre id="transfer-error-text"></pre>
                    </details>
                </div>
            </details>
            <section class="local-node-card" aria-label="Open this device's connection settings" role="button" tabindex="0">
                <span class="local-node-label">THIS DEVICE</span>
                <strong id="sidebar-device-name">Loading device...</strong>
                <span id="sidebar-device-address">Checking connection...</span>
                <span id="sidebar-role" class="role-badge">Client</span>
            </section>
        </aside>
        <div id="sidebar-resize-handle" class="sidebar-resize-handle" role="separator" aria-orientation="vertical" aria-label="Resize sidebar" tabindex="0"></div>
        <div class="workspace-shell">
            <header class="workspace-header">
                <div>
                    <h1 id="workspace-title">FileSync Workspace</h1>
                    <p><span id="workspace-subtitle-dot" class="folder-dot"></span><span id="workspace-subtitle">Synced Files</span></p>
                </div>
            </header>
            <main id="sync-dashboard-panel" class="app-tab-panel" aria-labelledby="sync-dashboard-tab">
                <div id="connection-banner" class="connection-banner" role="status" hidden>
                    <div class="connection-banner-left">
                        <span id="banner-alert-icon" class="icon-slot-16"></span>
                        <span id="connection-banner-message">Connect this device before syncing files.</span>
                    </div>
                    <button id="open-connections-button" type="button">Open Connections</button>
                </div>
                <section class="select-file-to-sync">
                    <div class="min-w-0">
                        <h2>Synced Files</h2>
                        <p id="selected-files" class="file-path">No files selected</p>
                    </div>
                    <div class="header-actions">
                        <span class="sync-folder-hint">Watched folder: <strong>Synced Files</strong></span>
                        <button id="new-folder-button" class="btn-secondary" type="button" title="Create a new folder inside Synced Files">
                            <span id="new-folder-icon" class="icon-slot-16"></span>
                            <span>New Folder</span>
                        </button>
                        <button id="add-folder-button" class="btn-secondary" type="button" title="Add an existing folder from your computer">
                            <span id="add-folder-icon" class="icon-slot-16"></span>
                            <span>Add Folder</span>
                        </button>
                        <button id="select-file-button" class="btn-primary" type="button">
                            <span id="add-files-icon" class="icon-slot-16"></span>
                            <span>Add Files</span>
                        </button>
                    </div>
                </section>
                <section class="file-details" aria-label="Synced Files drop area">
                    <div class="file-table-bar">
                        <p id="file-list-status" role="status"></p>
                        <div class="file-table-tools">
                            <label class="file-search" for="file-search-input">
                                <span id="file-search-icon" class="icon-slot-16"></span>
                                <span class="sr-only">Search Synced Files</span>
                                <input id="file-search-input" type="search" placeholder="Search files" autocomplete="off">
                            </label>
                            <details class="file-filter-menu">
                                <summary id="file-filter-summary">
                                    <span id="file-filter-icon" class="icon-slot-16"></span>
                                    <span>Filters</span>
                                </summary>
                                <div class="file-filter-popover">
                                    <label for="file-status-filter-input">Sync status
                                        <select id="file-status-filter-input"><option value="">All statuses</option></select>
                                    </label>
                                    <label for="file-type-filter-input">File type
                                        <select id="file-type-filter-input">
                                            <option value="">All types</option>
                                            <option value="folder">Folder</option>
                                            <option value="document">Documents</option>
                                            <option value="spreadsheet">Spreadsheets</option>
                                            <option value="pdf">PDFs</option>
                                            <option value="image">Images</option>
                                            <option value="video">Videos</option>
                                            <option value="other">Other files</option>
                                        </select>
                                    </label>
                                    <label for="file-date-filter-input">Date modified
                                        <select id="file-date-filter-input">
                                            <option value="all">All dates</option>
                                            <option value="today">Today</option>
                                            <option value="week">Last 7 days</option>
                                            <option value="month">Last 30 days</option>
                                            <option value="custom">Custom range</option>
                                        </select>
                                    </label>
                                    <div id="custom-date-range" class="custom-date-range" hidden>
                                        <label for="file-date-start">From <input id="file-date-start" type="date"></label>
                                        <label for="file-date-end">To <input id="file-date-end" type="date"></label>
                                    </div>
                                    <label for="file-size-filter-input">File size
                                        <select id="file-size-filter-input">
                                            <option value="">All sizes</option>
                                            <option value="small">Under 10 MB</option>
                                            <option value="medium">10–100 MB</option>
                                            <option value="large">Over 100 MB</option>
                                        </select>
                                    </label>
                                    <button id="clear-filters-button" class="clear-filters-button" type="button" disabled>Clear filters</button>
                                </div>
                            </details>
                            <button id="refresh-files-button" class="table-icon-button" type="button" title="Reload the Synced Files list">
                                <span id="refresh-files-icon" class="icon-slot-16"></span>
                                <span id="refresh-files-label">Refresh</span>
                            </button>
                            <span id="chunk-size-readout" class="chunk-size-readout">Chunk: 4 KiB</span>
                        </div>
                    </div>
                    <nav id="folder-breadcrumbs" class="folder-breadcrumbs" aria-label="Synced Files folder path"></nav>
                    <div id="file-table-scroll" class="file-table-scroll" tabindex="0" role="region" aria-label="Files in Synced Files, scroll to view more">
                        <table class="file-table">
                            <thead>
                                <tr>
                                    <th><input id="select-all-files" type="checkbox" aria-label="Select all files"></th>
                                    <th>Name</th>
                                    <th>Status</th>
                                    <th>Size</th>
                                    <th>Modified</th>
                                    <th>Chunk Size</th>
                                </tr>
                            </thead>
                            <tbody id="synced-file-list"></tbody>
                        </table>
                    </div>
                    <div id="file-refresh-overlay" class="file-refresh-overlay" role="status" aria-live="polite" hidden>
                        <span class="file-refresh-spinner" aria-hidden="true"></span>
                        <span>Refreshing Synced Files folder…</span>
                    </div>
                    <div id="file-empty-state" class="file-empty-state" hidden>
                        <span id="empty-state-icon" class="icon-slot-16 empty-icon-slot"></span>
                        <p>No files in Synced Files</p>
                        <button id="empty-add-files" class="btn-secondary" type="button">
                            <span id="empty-add-icon" class="icon-slot-16"></span>
                            <span>Add Files</span>
                        </button>
                    </div>
                </section>
                <div id="workspace-activity-anchor"></div>
                <section id="sync-destination-section" class="sync-destination-section">
                    <div id="transfer-progress-list" class="transfer-progress-list" role="region" aria-label="Outgoing file transfers" tabindex="0" hidden>
                    <div id="transfer-progress-panel" class="transfer-progress-panel" hidden>
                        <div class="transfer-progress-copy">
                            <strong id="transfer-progress-title">Preparing transfer</strong>
                            <span id="transfer-progress-detail">Waiting to start</span>
                        </div>
                        <div class="transfer-progress-track" role="progressbar" aria-label="Transfer progress" aria-valuemin="0" aria-valuemax="100" aria-valuenow="0">
                            <span id="transfer-progress-bar"></span>
                        </div>
                        <div class="transfer-progress-actions">
                            <button id="pause-transfer-button" class="dock-secondary-action" type="button">Pause</button>
                            <button id="cancel-transfer-button" class="dock-danger-action" type="button">Cancel</button>
                        </div>
                    </div>
                    <div id="queued-transfer-cards" class="queued-transfer-cards"></div>
                    </div>
                    <div class="destination-heading">
                        <span id="selected-file-count" class="selection-pill">0 files selected</span>
                        <p id="sync-destination-status" role="status">Choose an online destination.</p>
                    </div>
                    <label class="auto-sync-toggle">
                        <input id="auto-sync-toggle" type="checkbox" disabled>
                        <span>Auto-sync on change</span>
                    </label>
                    <div class="destination-controls">
                        <span class="destination-label">Send to</span>
                        <div class="peer-picker">
                            <button id="peer-picker-trigger" class="peer-picker-trigger" type="button" popovertarget="peer-picker-popover" aria-haspopup="listbox" aria-expanded="false">
                                <span class="peer-picker-label">Select an online device</span>
                                <span id="peer-chevron-icon" class="icon-slot-16 peer-picker-chevron"></span>
                            </button>
                            <div id="peer-picker-popover" class="peer-picker-popover" popover="auto" role="listbox"></div>
                        </div>
                    </div>
                    <div class="transfer-actions">
                        <button id="sync-now-button" class="btn-primary" type="button">
                            <span id="sync-now-icon" class="icon-slot-16"></span>
                            <span class="btn-label">Sync Now</span>
                        </button>
                        <details id="transfer-diagnostics" class="transfer-diagnostics">
                            <summary class="diagnostics-summary">
                                <span id="diagnostics-icon" class="icon-slot-16"></span>
                                <span>Benchmark / Diagnostics</span>
                            </summary>
                            <div class="diagnostics-menu">
                                <div class="diagnostics-chunk-group">
                                    <span class="diagnostics-label">Fixed chunk size</span>
                                    <div id="chunk-size-pills" class="chunk-size-pills" role="group" aria-label="Fixed chunk size">
                                        <button type="button" class="chunk-pill" data-chunk-size="1024">1K</button>
                                        <button type="button" class="chunk-pill is-active" data-chunk-size="4096">4K</button>
                                        <button type="button" class="chunk-pill" data-chunk-size="16384">16K</button>
                                        <button type="button" class="chunk-pill" data-chunk-size="65536">64K</button>
                                        <button type="button" class="chunk-pill" data-chunk-size="262144">256K</button>
                                    </div>
                                </div>
                                <button id="pull-file-button" class="diagnostics-action" type="button">
                                    <span id="pull-icon" class="icon-slot-16"></span>
                                    <span>Pull Selected from Peer</span>
                                </button>
                                <button id="reconstruct-file-button" class="diagnostics-action" type="button">
                                    <span id="reconstruct-icon" class="icon-slot-16"></span>
                                    <span>Reconstruct / Recover Chunks</span>
                                </button>
                                <button id="send-whole-file-button" class="diagnostics-action" type="button">
                                    <span id="whole-file-icon" class="icon-slot-16"></span>
                                    <span class="btn-label">Send Whole File</span>
                                </button>
                            </div>
                        </details>
                    </div>
                    <details id="transfer-queue" class="transfer-queue" hidden>
                        <summary><span id="transfer-queue-count">Queue</span></summary>
                        <ul id="transfer-queue-list" tabindex="0" aria-label="Recent and queued transfers"></ul>
                    </details>
                </section>
            </main>
            <main id="connections-panel" class="app-tab-panel" aria-labelledby="connections-tab" hidden>
                <div class="connections-heading">
                    <p>Configure this device, pair clients, and manage registered devices on your local network.</p>
                </div>
                <div class="connection-panel">
                    <div id="role-selector-bar" class="role-selector-bar">
                        <div class="role-selector-copy">
                            <div class="role-selector-title-row">
                                <label for="node-role-select">Device role</label>
                                <span id="node-role-badge" class="role-badge">Select a role</span>
                            </div>
                            <span id="node-role-hint" class="role-selector-hint">Choose Client to pair with a coordinator, or Coordinator to host a sync group.</span>
                        </div>
                        <select id="node-role-select" aria-label="Device role">
                            <option value="" selected>Select a role...</option>
                            <option value="client">Client</option>
                            <option value="coordinator">Coordinator</option>
                        </select>
                    </div>
                    <div class="setup-column">
                        <div id="client-connection-controls" class="setup-card">
                            <div class="setup-heading">
                                <div class="setup-heading-row">
                                    <h3>Connect to a coordinator</h3>
                                    <button id="change-coordinator-button" class="link-action-button" type="button" hidden>← Return</button>
                                </div>
                                <p>Find a coordinator on your LAN to enter a pairing code.</p>
                            </div>
                            <button id="find-coordinator-button" class="btn-secondary" type="button">
                                <span id="search-coord-icon" class="icon-slot-16"></span>
                                <span>Find Coordinator</span>
                            </button>
                            <div id="coordinator-search-results" aria-live="polite"></div>
                            <button id="toggle-manual-coordinator-button" class="link-action-button" type="button">Enter address manually</button>
                            <div id="client-pairing-fields" class="client-pairing-fields" hidden>
                                <div class="field-group">
                                    <label for="coordinator-address">Coordinator address</label>
                                    <input id="coordinator-address" placeholder="192.168.1.10:8080" autocomplete="off">
                                </div>
                                <div class="field-group">
                                    <label id="pairing-code-label" for="pairing-code">Six-digit pairing code</label>
                                    <input id="pairing-code" maxlength="6" inputmode="numeric" placeholder="000 000" autocomplete="one-time-code">
                                </div>
                                <p class="connection-guidance">Ask the coordinator to open a pairing window, then enter the code.</p>
                                <div id="pairing-lockout" class="pairing-lockout" aria-live="assertive" hidden></div>
                                <div class="client-pairing-actions">
                                    <button id="save-coordinator-button" class="btn-primary" type="button">Connect</button>
                                </div>
                            </div>
                        </div>
                        <div id="client-connected-panel" class="setup-card" hidden>
                            <div class="setup-heading">
                                <h3 id="client-connected-title">Connected to coordinator</h3>
                                <p id="client-connected-subtitle">This device is paired and ready to sync.</p>
                            </div>
                            <div id="client-connected-details"></div>
                            <div class="client-connected-actions">
                                <button id="reconnect-coordinator-button" class="btn-primary" type="button" hidden>Reconnect</button>
                                <button id="disconnect-coordinator-button" class="btn-secondary" type="button">Disconnect</button>
                                <button id="connected-change-coordinator-button" class="btn-secondary" type="button" title="Switch to a different coordinator">Switch</button>
                                <button id="forget-registration-button" class="btn-danger-outline" type="button" title="Forget saved registration data">Forget</button>
                            </div>
                        </div>
                        <div id="coordinator-start-card" class="setup-card coordinator-start-card" hidden>
                            <div class="setup-heading">
                                <h3>Coordinator setup</h3>
                            </div>
                            <div class="coordinator-start-body">
                                <div class="field-group">
                                    <label>Address</label>
                                    <div class="copy-address-row">
                                        <code id="coordinator-address-preview">Detecting...</code>
                                        <button id="copy-coordinator-address-button" class="btn-secondary" type="button">Copy</button>
                                    </div>
                                </div>
                                <div class="field-group">
                                    <label for="coordinator-custom-name">Name</label>
                                    <input id="coordinator-custom-name" maxlength="80" placeholder="RabindraPC" autocomplete="off">
                                </div>
                                <label class="coordinator-checkbox-row">
                                    <input id="coordinator-discoverable" type="checkbox" checked>
                                    <span>Discoverable on LAN</span>
                                </label>
                                <label class="coordinator-checkbox-row">
                                    <input id="coordinator-auto-pair" type="checkbox">
                                    <span>Auto-open pairing code on start</span>
                                </label>
                            </div>
                        </div>
                        <div id="coordinator-pairing-controls" class="setup-card coordinator-pairing-card" hidden>
                            <div class="setup-heading">
                                <h3>Pairing / Add Clients</h3>
                                <p>Open a 2-minute window so one or more devices can pair with this code.</p>
                            </div>
                            <button id="start-pairing-button" class="btn-primary" type="button">Allow New Devices for 2 Minutes</button>
                            <div id="pairing-status" class="pairing-code-card" aria-live="polite">
                                <strong id="pairing-code-display">Pairing closed</strong>
                                <span id="pairing-countdown">Create a code when clients are ready.</span>
                            </div>
                            <button id="stop-pairing-button" class="coordinator-stop-pairing-btn is-hidden-slot" type="button" disabled>Stop Code</button>
                            <div class="coordinator-session-footer">
                                <span class="coordinator-session-label">Coordinator session</span>
                                <button id="stop-coordinator-button" class="btn-danger-outline" type="button">End Coordinator Session</button>
                            </div>
                        </div>
                    </div>
                    <section class="connection-summary">
                        <h3>This device</h3>
                        <div id="registration-status" aria-live="polite">Loading device registration...</div>
                        <div id="connection-help" aria-live="polite"></div>
                    </section>
                </div>
                <section class="registered-devices-section">
                    <div class="registered-devices-heading">
                        <div>
                            <h3 id="registered-devices-heading">Registered devices</h3>
                            <p>Choose your sync destination in Sync Workspace. <span id="registered-devices-status" class="registered-devices-status"></span></p>
                        </div>
                        <button id="registered-devices-button" class="btn-secondary refresh-button" type="button">
                            <span id="refresh-devices-icon" class="icon-slot-16 refresh-icon"></span>
                            <span class="refresh-label">Refresh</span>
                        </button>
                    </div>
                    <div id="connected-devices" role="region" aria-labelledby="registered-devices-heading">
                        <p>Registered devices will appear after coordinator setup.</p>
                    </div>
                </section>
            </main>
        </div>
    </div>
`;

// Attach Lucide vector icons into all fixed shell icon slots.
mountIcon('#brand-icon', ArrowLeftRight, { size: 16, strokeWidth: 2 });
mountIcon('#nav-sync-icon', FolderSync, { size: 16 });
mountIcon('#nav-connections-icon', Network, { size: 16 });
mountIcon('#nav-conflicts-icon', AlertTriangle, { size: 16 });
mountIcon('#nav-archive-icon', Archive, { size: 16 });
mountIcon('#nav-settings-icon', Settings, { size: 16 });
mountIcon('#banner-alert-icon', AlertTriangle, { size: 16 });
mountIcon('#new-folder-icon', FolderPlus, { size: 16 });
mountIcon('#add-folder-icon', Folder, { size: 16 });
mountIcon('#add-files-icon', Plus, { size: 16 });
mountIcon('#empty-state-icon', FileIcon, { size: 22, strokeWidth: 1.5 });
mountIcon('#empty-add-icon', Plus, { size: 16 });
mountIcon('#peer-chevron-icon', ChevronDown, { size: 15 });
mountIcon('#sync-now-icon', Send, { size: 15 });
mountIcon('#diagnostics-icon', SlidersHorizontal, { size: 15 });
mountIcon('#pull-icon', Download, { size: 15 });
mountIcon('#reconstruct-icon', CheckCircle2, { size: 15 });
mountIcon('#whole-file-icon', Send, { size: 15 });
mountIcon('#activity-icon', Activity, { size: 14 });
mountIcon('#search-coord-icon', Search, { size: 15 });
mountIcon('#refresh-devices-icon', RefreshCw, { size: 15 });
mountIcon('#file-search-icon', Search, { size: 14 });
mountIcon('#refresh-files-icon', RefreshCw, { size: 15 });
mountIcon('#file-filter-icon', SlidersHorizontal, { size: 14 });

type PrimaryTabKey = 'sync' | 'connections';

interface DiscoveredPeerRecord {
    id: string;
    name: string;
    ip: string;
    port: number;
    online: boolean;
    lastSeen?: string;
    coordinator?: boolean;
}

interface OutgoingProgressPayload {
    fileName: string;
    address: string;
    phase: string;
    chunksSent: number;
    totalChunks: number;
    bytesSent: number;
    totalBytes: number;
    preparationStep?: string;
    bytesPrepared?: number;
}

interface QueuedTransferItem {
    label: string;
    state: 'Queued' | 'Sending' | 'Complete' | 'Cancelled' | 'Failed';
}

interface BackendLogPayload {
    level: SystemLogLevel;
    source: string;
    message: string;
}

// Tab metadata mapping panel DOM IDs and header labels.
const primaryTabMetadata: Record<PrimaryTabKey, { tabID: string; panelID: string; title: string; subtitle: string }> = {
    sync: {
        tabID: 'sync-dashboard-tab',
        panelID: 'sync-dashboard-panel',
        title: 'FileSync Workspace',
        subtitle: 'Synced Files',
    },
    connections: {
        tabID: 'connections-tab',
        panelID: 'connections-panel',
        title: 'Connections & Peers',
        subtitle: 'Device registration and pairing',
    },
};

const minSidebarPx = 200;
const maxSidebarPx = 380;
const maxFeedLines = 5;

const backendGoReady = () => Boolean((window as { go?: unknown }).go);
const runtimeBusReady = () => Boolean((window as { runtime?: unknown }).runtime);

// Responsive activity card placement and sidebar splitter references.
const activityCardNode = document.getElementById('live-activity-card');
const activityAnchorNode = document.getElementById('workspace-activity-anchor');
const nodeSummaryCard = document.querySelector<HTMLElement>('.local-node-card');
const compactMediaQuery = window.matchMedia('(max-width: 720px)');
const splitterHandleEl = document.getElementById('sidebar-resize-handle');

// Registration and peer state.
let targetPeerAddress: string | null = null;
let targetPeerId: string | null = null;
let showingCoordSearch = false;
let coordScanActive = false;
let statusPollBusy = false;
let roleFormHydrated = false;
let roleFormDirty = false;
let localPeerId = '';
let localPeerName = '';
let localBindAddress = '';
let localRunsCoord = false;
let pairingDeadlineMs = 0;
let currentPairCode = '';
let lockoutDeadlineMs = 0;
let remainingPairTries = 5;
let initialTabChosen = false;
let previousRegDigest = '';
let cachedPeerList: DiscoveredPeerRecord[] = [];
let retryDeadlineMs = 0;
let localNodeRegistered = false;
let manualFieldsVisible = false;
let currentRegState = 'not-configured';
let boundCoordAddress = '';
let coordDiscoverFlag = true;

// Connections & pairing controls.
const roleDropdownEl = document.querySelector<HTMLSelectElement>('#node-role-select');
const selectedRoleIsCoord = () => roleDropdownEl?.value === 'coordinator';
const coordAddrInputEl = document.querySelector<HTMLInputElement>('#coordinator-address');
const pairCodeInputEl = document.querySelector<HTMLInputElement>('#pairing-code');
const openPairWindowBtn = document.querySelector<HTMLButtonElement>('#start-pairing-button');
const applyRoleActionBtn = document.querySelector<HTMLButtonElement>('#save-coordinator-button');
const peerListContainerEl = document.getElementById('connected-devices');
const peerListObserver = new ResizeObserver(adjustPeerListHeight);

// Transfer dock and selection state.
const chosenEntryPaths = new Set<string>();
let activeSelectionOrigin = 'Synced Files';
const recentActivityEl = document.getElementById('recent-activity');
const rawErrorDetailsEl = document.querySelector<HTMLDetailsElement>('#transfer-error-details');
const rawErrorTextEl = document.querySelector<HTMLElement>('#transfer-error-text');
const activeCardPanelEl = document.querySelector<HTMLElement>('#transfer-progress-panel');
const activeCardListEl = document.querySelector<HTMLElement>('#transfer-progress-list');
const waitingCardStackEl = document.querySelector<HTMLElement>('#queued-transfer-cards');
const activeCardTitleEl = document.querySelector<HTMLElement>('#transfer-progress-title');
const activeCardDetailEl = document.querySelector<HTMLElement>('#transfer-progress-detail');
const activeCardTrackEl = document.querySelector<HTMLElement>('.transfer-progress-track');
const activeCardFillEl = document.querySelector<HTMLElement>('#transfer-progress-bar');
const pauseTransferBtn = document.querySelector<HTMLButtonElement>('#pause-transfer-button');
const cancelTransferBtn = document.querySelector<HTMLButtonElement>('#cancel-transfer-button');
const historyDetailsEl = document.querySelector<HTMLDetailsElement>('#transfer-queue');
const historySummaryEl = document.querySelector<HTMLElement>('#transfer-queue-count');
const historyListEl = document.querySelector<HTMLUListElement>('#transfer-queue-list');
const autoSyncToggleEl = document.querySelector<HTMLInputElement>('#auto-sync-toggle');
const chunkSizeBadgeEl = document.getElementById('chunk-size-readout');
const chunkPresetBtns = Array.from(document.querySelectorAll<HTMLButtonElement>('#chunk-size-pills .chunk-pill'));
const pullSelectedBtn = document.querySelector<HTMLButtonElement>('#pull-file-button');
const rebuildSelectedBtn = document.querySelector<HTMLButtonElement>('#reconstruct-file-button');
const syncSelectedBtn = document.querySelector<HTMLButtonElement>('#sync-now-button');
const sendWholeBtn = document.querySelector<HTMLButtonElement>('#send-whole-file-button');
const diagnosticsMenuEl = document.querySelector<HTMLDetailsElement>('#transfer-diagnostics');

let transferBusyFlag = false;
let transferPausedFlag = false;
let activeChunkBytes = 4096;
let pendingQueueItems: QueuedTransferItem[] = [];
const completedQueueItems: QueuedTransferItem[] = [];
let runningTransferJob: (Pick<OutgoingProgressPayload, 'fileName' | 'address'> & {
    cancellation?: Promise<boolean>;
    lastProgress?: OutgoingProgressPayload;
}) | null = null;

// Workspace file browser state and controls.
const addFilesTriggerBtn = document.querySelector<HTMLButtonElement>('#select-file-button');
const searchQueryInputEl = document.querySelector<HTMLInputElement>('#file-search-input');
const statusFilterEl = document.querySelector<HTMLSelectElement>('#file-status-filter-input');
const dateFilterEl = document.querySelector<HTMLSelectElement>('#file-date-filter-input');
const typeFilterEl = document.querySelector<HTMLSelectElement>('#file-type-filter-input');
const sizeFilterEl = document.querySelector<HTMLSelectElement>('#file-size-filter-input');
const customDateBoxEl = document.querySelector<HTMLElement>('#custom-date-range');
const dateFromInputEl = document.querySelector<HTMLInputElement>('#file-date-start');
const dateToInputEl = document.querySelector<HTMLInputElement>('#file-date-end');
const filterPopoverEl = document.querySelector<HTMLDetailsElement>('.file-filter-menu');
const filterLabelSpanEl = document.querySelector<HTMLElement>('#file-filter-summary span:last-child');
const reloadFilesBtn = document.querySelector<HTMLButtonElement>('#refresh-files-button');
const reloadFilesTextEl = document.querySelector<HTMLElement>('#refresh-files-label');
const filePanelSectionEl = document.querySelector<HTMLElement>('.file-details');
const refreshOverlayEl = document.querySelector<HTMLElement>('#file-refresh-overlay');
const fileTableElement = document.querySelector('.file-table');
const fileTableObserver = new ResizeObserver(adjustFileTableHeight);

let fileScanBusy = false;
let lastRenderedSignature = '';
let activeSearchText = '';
let activeStatusKey = '';
let activeDateKey = 'all';
let activeTypeKey = '';
let activeSizeKey = '';
let openDirectoryPath = '';
let cachedFileEntries: { name: string; size: number; modified: string; isDir?: boolean; lastSyncChunkSize?: number }[] = [];
let draggingEntryPaths: string[] = [];
let dragSelectActive = false;
let dragSelectCheck = true;
let dragAnchorPath: string | null = null;
let dragMovedRows = false;
let skipNextRowClick = false;
let openContextMenuEl: HTMLDivElement | null = null;
let contextMenuOwnerBtn: HTMLButtonElement | null = null;
const filterRefreshCallbacks: (() => void)[] = [];
let compactFeedHistory: string[] = [];

/**
 * Move Live Activity between the sidebar and compact workspace anchor.
 */
function positionActivityCard() {
    if (!activityCardNode || !activityAnchorNode || !nodeSummaryCard) return;
    if (compactMediaQuery.matches) {
        activityAnchorNode.appendChild(activityCardNode);
        return;
    }
    nodeSummaryCard.parentElement?.insertBefore(activityCardNode, nodeSummaryCard);
}

/**
 * Clamp and persist the desktop sidebar width CSS custom property.
 */
function applySidebarWidth(requestedWidthPx: number) {
    const clampedWidthPx = Math.min(maxSidebarPx, Math.max(minSidebarPx, Math.round(requestedWidthPx)));
    document.documentElement.style.setProperty('--sidebar-width', `${clampedWidthPx}px`);
    window.localStorage.setItem('filesync-sidebar-width', String(clampedWidthPx));
}

/**
 * Switch between Sync Workspace and Connections & Peers tabs and update ARIA state.
 */
function activatePrimaryTab(targetTabKey: PrimaryTabKey) {
    for (const [candidateKey, tabDescriptor] of Object.entries(primaryTabMetadata) as [PrimaryTabKey, typeof primaryTabMetadata[PrimaryTabKey]][]) {
        const isTargetTab = candidateKey === targetTabKey;
        const tabButtonEl = document.getElementById(tabDescriptor.tabID);
        const tabPanelEl = document.getElementById(tabDescriptor.panelID);
        if (tabPanelEl) tabPanelEl.hidden = !isTargetTab;
        if (tabButtonEl) {
            tabButtonEl.classList.toggle('active-tab', isTargetTab);
            tabButtonEl.setAttribute('aria-selected', String(isTargetTab));
        }
    }

    const activeTabMeta = primaryTabMetadata[targetTabKey];
    const headerTitleEl = document.getElementById('workspace-title');
    const headerSubtitleEl = document.getElementById('workspace-subtitle');
    if (headerTitleEl) headerTitleEl.textContent = activeTabMeta.title;
    if (headerSubtitleEl) headerSubtitleEl.textContent = activeTabMeta.subtitle;
}

/**
 * Open Connections and highlight the local device role selector.
 */
function focusRoleSelector() {
    activatePrimaryTab('connections');
    const roleBarEl = roleDropdownEl?.closest<HTMLElement>('.role-selector-bar');
    window.requestAnimationFrame(() => {
        roleBarEl?.scrollIntoView({ behavior: 'smooth', block: 'center' });
        roleBarEl?.classList.add('role-card-target');
        roleDropdownEl?.focus({ preventScroll: true });
        window.setTimeout(() => roleBarEl?.classList.remove('role-card-target'), 1400);
    });
}

/**
 * Format an IP and port into host:port, bracketing IPv6 addresses.
 */
function formatPeerEndpoint(peerRecordObj: DiscoveredPeerRecord): string {
    return peerRecordObj.ip.includes(':')
        ? `[${peerRecordObj.ip}]:${peerRecordObj.port}`
        : `${peerRecordObj.ip}:${peerRecordObj.port}`;
}

/**
 * Format an ISO timestamp into a detailed local date-time tooltip string.
 */
function formatPeerLastSeen(isoTimestampStr: string): string {
    const parsedDateVal = new Date(isoTimestampStr);
    if (Number.isNaN(parsedDateVal.getTime())) return isoTimestampStr;
    return new Intl.DateTimeFormat(undefined, {
        year: 'numeric',
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
        second: '2-digit',
        timeZoneName: 'short',
    }).format(parsedDateVal);
}

/**
 * Format byte sizes for transfer progress cards.
 */
function formatProgressBytes(rawByteLength: number): string {
    if (rawByteLength < 1024) return `${rawByteLength} B`;
    if (rawByteLength < 1024 * 1024) return `${Math.round(rawByteLength / 1024)} KiB`;
    return `${(rawByteLength / (1024 * 1024)).toFixed(1)} MiB`;
}

/**
 * Format byte sizes for the workspace file table.
 */
function formatTableBytes(rawByteLength: number): string {
    if (rawByteLength < 1024) return `${rawByteLength} B`;
    if (rawByteLength < 1024 * 1024) return `${(rawByteLength / 1024).toFixed(rawByteLength < 10 * 1024 ? 1 : 0)} KB`;
    return `${(rawByteLength / (1024 * 1024)).toFixed(1)} MB`;
}

/**
 * Format chunk sizes in B, KiB, or MiB for table and readout labels.
 */
function formatBlockLabel(chunkSizeVal?: number): string {
    if (!chunkSizeVal || chunkSizeVal <= 0) return '—';
    if (chunkSizeVal < 1024) return `${chunkSizeVal} B`;
    if (chunkSizeVal < 1024 * 1024) return `${Math.round(chunkSizeVal / 1024)} KiB`;
    const megabyteVal = chunkSizeVal / (1024 * 1024);
    return `${Number.isInteger(megabyteVal) ? megabyteVal : megabyteVal.toFixed(1)} MiB`;
}

/**
 * Format a file modification timestamp using the local locale.
 */
function formatEntryTimestamp(isoTimestampStr: string): string {
    const parsedDateVal = new Date(isoTimestampStr);
    return Number.isNaN(parsedDateVal.getTime()) ? isoTimestampStr : parsedDateVal.toLocaleString();
}

/**
 * Return the parent folder relative path for a workspace item.
 */
function resolveParentPath(relativeEntryPath: string): string {
    const lastSlashIdx = relativeEntryPath.lastIndexOf('/');
    return lastSlashIdx > 0 ? relativeEntryPath.slice(0, lastSlashIdx) : '';
}

/**
 * Return the trailing filename or folder name from a relative path.
 */
function extractLeafName(relativeEntryPath: string): string {
    const lastSlashIdx = relativeEntryPath.lastIndexOf('/');
    return lastSlashIdx >= 0 ? relativeEntryPath.slice(lastSlashIdx + 1) : relativeEntryPath;
}

/**
 * Detect Go local registration database/identity startup failures.
 */
function isLocalStartupFailure(rawErrorObj: unknown): boolean {
    return String(rawErrorObj ?? '').includes('local registration startup failed:');
}

/**
 * Translate raw coordinator and TLS errors into actionable user messages.
 */
function describeConnectionFailure(rawErrorObj: unknown): string {
    if (isLocalStartupFailure(rawErrorObj)) {
        return 'FileSync could not start registration on this device. Open Technical details for the cause.';
    }
    const lowerErrorStr = String(rawErrorObj ?? '').toLowerCase();
    if (lowerErrorStr.includes('deadline exceeded') || lowerErrorStr.includes('timed out')) {
        return 'Coordinator did not respond. Confirm FileSync is open and both computers are on the same network.';
    }
    if (lowerErrorStr.includes('connection refused')) {
        return 'The computer was found, but FileSync is not accepting connections on port 8080.';
    }
    if (lowerErrorStr.includes('pairing is closed')) {
        return 'Pairing is closed. Ask the coordinator to click Allow New Devices.';
    }
    if (lowerErrorStr.includes('pairing code is invalid') || lowerErrorStr.includes('pairing code is incorrect')) {
        return 'Incorrect pairing code. Check the code shown on the coordinator.';
    }
    if (lowerErrorStr.includes('too many pairing attempts')) {
        return 'Too many incorrect pairing attempts. Wait five minutes before trying again.';
    }
    if (lowerErrorStr.includes('authentication') || lowerErrorStr.includes('not registered')) {
        return 'This device is not authenticated. Pair it with the coordinator again.';
    }
    if (lowerErrorStr.includes('unavailable')) {
        return 'Coordinator unavailable. Check its address, firewall permission, and network connection.';
    }
    return String(rawErrorObj ?? 'Connection failed.');
}

/**
 * Translate raw peer transfer errors into readable activity notices.
 */
function describeTransferFailure(rawErrorObj: unknown): string {
    const lowerErrorStr = String(rawErrorObj ?? '').toLowerCase();
    if (lowerErrorStr.includes('deadline exceeded') || lowerErrorStr.includes('timed out')) {
        return 'Destination device did not respond. Confirm FileSync is open and both computers are on the same network.';
    }
    if (lowerErrorStr.includes('connection refused')) {
        return 'The destination was found, but FileSync is not accepting connections on port 8080.';
    }
    return String(rawErrorObj ?? 'Transfer failed.');
}

/**
 * Populate a container with key/value metadata rows.
 */
function populateMetadataRows(targetContainerEl: HTMLElement, labelValuePairs: string[][]) {
    targetContainerEl.replaceChildren();
    for (const [rowLabelStr, rowValueStr] of labelValuePairs) {
        const rowWrapperEl = document.createElement('div');
        rowWrapperEl.className = 'registration-detail-row';
        const keySpanEl = document.createElement('span');
        keySpanEl.className = 'registration-detail-label';
        keySpanEl.textContent = `${rowLabelStr}:`;
        const valSpanEl = document.createElement('span');
        valSpanEl.className = 'registration-detail-value';
        valSpanEl.textContent = rowValueStr;
        rowWrapperEl.append(keySpanEl, valSpanEl);
        targetContainerEl.appendChild(rowWrapperEl);
    }
}

/**
 * Prepend a status line into the 5-item compact Live Activity feed.
 */
function pushRecentActivityLine(activityMessageStr: string) {
    const trimmedMessage = activityMessageStr.trim();
    if (!trimmedMessage) return;
    compactFeedHistory.unshift(trimmedMessage);
    compactFeedHistory = compactFeedHistory.slice(0, maxFeedLines);
    if (recentActivityEl && !transferBusyFlag) {
        recentActivityEl.textContent = compactFeedHistory.join('\n');
    }
}

/**
 * Dismiss the peer picker popover if open.
 */
function dismissPeerPopover() {
    const popoverNode = document.getElementById('peer-picker-popover') as (HTMLElement & { hidePopover?: () => void }) | null;
    if (!popoverNode) return;
    try {
        popoverNode.hidePopover?.();
    } catch {
        // Ignore when popover is already hidden or unsupported.
    }
}

/**
 * Rebuild the destination peer picker button and popover list.
 */
function rebuildPeerPicker(peerListItems: DiscoveredPeerRecord[]) {
    const pickerButtonEl = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    const pickerPopoverEl = document.getElementById('peer-picker-popover');
    if (!pickerButtonEl || !pickerPopoverEl) return;

    const reachablePeers = peerListItems.filter((peerObj) => peerObj.online && peerObj.id !== localPeerId);
    const chosenPeerObj = reachablePeers.find((peerObj) => peerObj.id === targetPeerId);
    const triggerCaptionStr = targetPeerId === '__all__' && reachablePeers.length > 0
        ? `All online peers (${reachablePeers.length})`
        : chosenPeerObj
            ? `${chosenPeerObj.name || 'Unknown device'} — ${formatPeerEndpoint(chosenPeerObj)}`
            : 'Select an online device';

    const labelSpanEl = document.createElement('span');
    labelSpanEl.className = 'peer-picker-label';
    labelSpanEl.textContent = triggerCaptionStr;
    const chevronSlotEl = document.createElement('span');
    chevronSlotEl.className = 'icon-slot-16 peer-picker-chevron';
    chevronSlotEl.appendChild(createLucideIcon(ChevronDown, { size: 15 }));
    pickerButtonEl.replaceChildren(labelSpanEl, chevronSlotEl);
    pickerPopoverEl.replaceChildren();

    if (reachablePeers.length === 0) {
        const emptyHintEl = document.createElement('p');
        emptyHintEl.className = 'muted-text';
        emptyHintEl.textContent = 'No online peers are available.';
        pickerPopoverEl.appendChild(emptyHintEl);
        return;
    }

    if (reachablePeers.length > 1) {
        const broadcastOptionBtn = document.createElement('button');
        broadcastOptionBtn.type = 'button';
        broadcastOptionBtn.className = 'peer-option';
        broadcastOptionBtn.classList.toggle('is-selected', targetPeerId === '__all__');
        broadcastOptionBtn.setAttribute('role', 'option');
        broadcastOptionBtn.setAttribute('aria-selected', String(targetPeerId === '__all__'));
        const dotIndicatorEl = document.createElement('span');
        dotIndicatorEl.className = 'peer-dot';
        const copyStackEl = document.createElement('span');
        const titleStrongEl = document.createElement('strong');
        titleStrongEl.textContent = `All online peers (${reachablePeers.length})`;
        const descSmallEl = document.createElement('small');
        descSmallEl.textContent = 'Sync selected files to every connected device';
        copyStackEl.append(titleStrongEl, descSmallEl);
        broadcastOptionBtn.append(dotIndicatorEl, copyStackEl);
        broadcastOptionBtn.addEventListener('click', () => {
            applyTargetDestination(targetPeerId === '__all__' ? '' : '__all__');
            dismissPeerPopover();
        });
        pickerPopoverEl.appendChild(broadcastOptionBtn);
    }

    for (const peerRecordObj of reachablePeers) {
        const singleOptionBtn = document.createElement('button');
        singleOptionBtn.type = 'button';
        singleOptionBtn.className = 'peer-option';
        singleOptionBtn.classList.toggle('is-selected', peerRecordObj.id === targetPeerId);
        singleOptionBtn.setAttribute('role', 'option');
        singleOptionBtn.setAttribute('aria-selected', String(peerRecordObj.id === targetPeerId));
        const dotIndicatorEl = document.createElement('span');
        dotIndicatorEl.className = 'peer-dot';
        const copyStackEl = document.createElement('span');
        const titleStrongEl = document.createElement('strong');
        titleStrongEl.textContent = peerRecordObj.name || 'Unknown device';
        const detailSmallEl = document.createElement('small');
        detailSmallEl.textContent = `${formatPeerEndpoint(peerRecordObj)}${peerRecordObj.coordinator ? ' · Coordinator' : ''}`;
        copyStackEl.append(titleStrongEl, detailSmallEl);
        singleOptionBtn.append(dotIndicatorEl, copyStackEl);
        singleOptionBtn.addEventListener('click', () => {
            applyTargetDestination(peerRecordObj.id === targetPeerId ? '' : peerRecordObj.id);
            dismissPeerPopover();
        });
        pickerPopoverEl.appendChild(singleOptionBtn);
    }
}

/**
 * Update the active sync destination and synchronize auto-sync target if enabled.
 */
function applyTargetDestination(chosenDestinationId: string) {
    const destStatusEl = document.getElementById('sync-destination-status');
    if (chosenDestinationId === '__all__') {
        const onlineCountNum = cachedPeerList.filter((peerObj) => peerObj.online && peerObj.id !== localPeerId).length;
        targetPeerId = '__all__';
        targetPeerAddress = '__all__';
        if (destStatusEl) destStatusEl.textContent = `Selected: All online peers (${onlineCountNum})`;
        rebuildPeerPicker(cachedPeerList);
        syncActionAvailability();
        if (autoSyncToggleEl?.checked) void saveAutoSyncSetting();
        return;
    }

    const matchedPeerObj = cachedPeerList.find((peerObj) => peerObj.id === chosenDestinationId && peerObj.online);
    targetPeerId = matchedPeerObj?.id ?? null;
    targetPeerAddress = matchedPeerObj ? formatPeerEndpoint(matchedPeerObj) : null;
    if (destStatusEl) {
        destStatusEl.textContent = matchedPeerObj
            ? `Selected: ${matchedPeerObj.name || 'Unknown device'} (${targetPeerAddress})`
            : 'Choose an online destination.';
    }
    rebuildPeerPicker(cachedPeerList);
    syncActionAvailability();
    if (autoSyncToggleEl?.checked) void saveAutoSyncSetting();
}

/**
 * Reconcile the selected destination after a peer list refresh.
 */
function refreshTargetReadout(peerListItems: DiscoveredPeerRecord[]) {
    cachedPeerList = peerListItems;
    const destStatusEl = document.getElementById('sync-destination-status');
    if (!destStatusEl) return;

    const reachablePeers = peerListItems.filter((peerObj) => peerObj.online && peerObj.id !== localPeerId);
    if (targetPeerId === '__all__' && reachablePeers.length > 0) {
        targetPeerAddress = '__all__';
        destStatusEl.textContent = `Selected: All online peers (${reachablePeers.length})`;
        rebuildPeerPicker(peerListItems);
        syncActionAvailability();
        return;
    }

    const matchedPeerObj = peerListItems.find((peerObj) => peerObj.id === targetPeerId && peerObj.online);
    if (matchedPeerObj) {
        targetPeerAddress = formatPeerEndpoint(matchedPeerObj);
        destStatusEl.textContent = `Selected: ${matchedPeerObj.name || 'Unknown device'} (${targetPeerAddress})`;
        rebuildPeerPicker(peerListItems);
        syncActionAvailability();
        return;
    }

    targetPeerId = null;
    targetPeerAddress = null;
    destStatusEl.textContent = reachablePeers.length > 0
        ? 'No destination selected.'
        : 'No other online devices are available.';
    rebuildPeerPicker(peerListItems);
    syncActionAvailability();
}

/**
 * Cap the registered devices list height to three complete cards.
 */
function adjustPeerListHeight() {
    if (!peerListContainerEl) return;
    const cardChildren = peerListContainerEl.children;
    const hasOverflowCards = cardChildren.length > 3;
    peerListContainerEl.tabIndex = hasOverflowCards ? 0 : -1;
    if (!hasOverflowCards) {
        peerListContainerEl.style.maxHeight = '';
        return;
    }
    if (peerListContainerEl.clientWidth === 0) return;

    const thirdCardBottomPx = cardChildren[2].getBoundingClientRect().bottom;
    const containerTopPx = peerListContainerEl.getBoundingClientRect().top;
    const visibleHeightPx = thirdCardBottomPx - containerTopPx + peerListContainerEl.scrollTop;
    peerListContainerEl.style.maxHeight = `${Math.ceil(visibleHeightPx)}px`;
}

/**
 * Re-observe the first three peer cards for layout resizes.
 */
function watchPeerCardHeights() {
    if (!peerListContainerEl) return;
    peerListObserver.disconnect();
    peerListObserver.observe(peerListContainerEl);
    for (const cardNodeEl of Array.from(peerListContainerEl.children).slice(0, 3)) {
        peerListObserver.observe(cardNodeEl);
    }
    adjustPeerListHeight();
}

/**
 * Render either discovered LAN coordinators or registered peer cards.
 */
function populatePeerDirectory(peerListItems: DiscoveredPeerRecord[]) {
    const targetListId = showingCoordSearch ? 'coordinator-search-results' : 'connected-devices';
    const listContainerEl = document.getElementById(targetListId);
    if (!listContainerEl) return;

    const savedScrollTop = listContainerEl.scrollTop;
    listContainerEl.replaceChildren();
    const sortedRemotePeers = peerListItems
        .filter((peerObj) => !localPeerId || peerObj.id !== localPeerId)
        .sort((leftPeerObj, rightPeerObj) => Number(rightPeerObj.online) - Number(leftPeerObj.online));

    if (sortedRemotePeers.length === 0) {
        if (!showingCoordSearch) refreshTargetReadout([]);
        listContainerEl.textContent = showingCoordSearch
            ? 'No coordinator found. Start one on another computer or enter its address manually.'
            : 'No other registered devices yet.';
        if (!showingCoordSearch) watchPeerCardHeights();
        return;
    }

    for (const peerRecordObj of sortedRemotePeers) {
        const peerEndpointStr = formatPeerEndpoint(peerRecordObj);
        const tooltipDetailStr = peerRecordObj.lastSeen
            ? `Last seen: ${formatPeerLastSeen(peerRecordObj.lastSeen)}\nDevice ID: ${peerRecordObj.id}`
            : '';

        if (showingCoordSearch) {
            const coordOptionBtn = document.createElement('button');
            coordOptionBtn.type = 'button';
            coordOptionBtn.className = 'device';
            coordOptionBtn.disabled = !peerRecordObj.online;
            if (tooltipDetailStr) coordOptionBtn.title = tooltipDetailStr;
            populateMetadataRows(coordOptionBtn, [
                ['Coordinator', peerRecordObj.name || 'Unknown device'],
                ['Address', peerEndpointStr],
                ['Status', 'Available — click to select'],
            ]);
            coordOptionBtn.addEventListener('click', () => {
                if (!roleDropdownEl || !coordAddrInputEl) return;
                roleDropdownEl.value = 'client';
                coordAddrInputEl.disabled = false;
                coordAddrInputEl.value = peerEndpointStr;
                manualFieldsVisible = true;
                roleFormDirty = true;
                syncRoleControls(false);
                pairCodeInputEl?.focus();
                const regStatusEl = document.getElementById('registration-status');
                if (regStatusEl) regStatusEl.textContent = 'Coordinator selected. Enter its pairing code and click Connect.';
            });
            listContainerEl.appendChild(coordOptionBtn);
            continue;
        }

        const peerCardNode = document.createElement('div');
        peerCardNode.className = 'registered-device-card';
        peerCardNode.classList.toggle('is-offline', !peerRecordObj.online);
        if (tooltipDetailStr) peerCardNode.title = tooltipDetailStr;
        populateMetadataRows(peerCardNode, [
            ['Device name', peerRecordObj.name || 'Unknown device'],
            ['Device ID', peerRecordObj.id || 'Not assigned'],
            ['Address', peerEndpointStr],
            ['Status', peerRecordObj.online ? 'Online' : 'Offline'],
            ['Role', peerRecordObj.coordinator ? 'Coordinator' : 'Client'],
        ]);

        const entryWrapperEl = document.createElement('div');
        entryWrapperEl.className = 'device-entry';
        entryWrapperEl.appendChild(peerCardNode);

        if (localRunsCoord && !peerRecordObj.coordinator) {
            const revokePeerBtn = document.createElement('button');
            revokePeerBtn.type = 'button';
            revokePeerBtn.className = 'remove-device-button';
            revokePeerBtn.append(createLucideIcon(Trash2, { size: 13 }), document.createTextNode('Remove device'));
            revokePeerBtn.addEventListener('click', async () => {
                const confirmedRemoval = await showConfirmDialog({
                    title: 'Remove Registered Device?',
                    message: `Remove ${peerRecordObj.name || 'this device'} from the coordinator? It will need a new pairing code to reconnect.`,
                    confirmLabel: 'Remove Device',
                    variant: 'danger',
                });
                if (!confirmedRemoval) return;
                revokePeerBtn.disabled = true;
                try {
                    await RemoveRegisteredDevice(peerRecordObj.id);
                    if (targetPeerId === peerRecordObj.id) {
                        targetPeerId = null;
                        targetPeerAddress = null;
                    }
                    await pollRegistrationState();
                } catch (revokeErr) {
                    showToast({ title: 'Cannot remove device', message: String(revokeErr), variant: 'error' });
                    revokePeerBtn.disabled = false;
                }
            });
            entryWrapperEl.appendChild(revokePeerBtn);
        }
        listContainerEl.appendChild(entryWrapperEl);
    }

    if (!showingCoordSearch) {
        watchPeerCardHeights();
        listContainerEl.scrollTop = savedScrollTop;
        refreshTargetReadout(sortedRemotePeers);
    }
}

/**
 * Scan the local network for available coordinators.
 */
async function scanLanCoordinators() {
    if (coordScanActive) return;
    coordScanActive = true;
    showingCoordSearch = true;
    targetPeerAddress = null;

    const searchResultEl = document.getElementById('coordinator-search-results');
    if (searchResultEl) searchResultEl.textContent = 'Searching for coordinators...';
    const findCoordBtn = document.querySelector<HTMLButtonElement>('#find-coordinator-button');
    if (findCoordBtn) findCoordBtn.disabled = true;

    try {
        const discoveredPeers = await DiscoverSyncPeerDevices();
        if (showingCoordSearch) {
            populatePeerDirectory((discoveredPeers || []).filter((peerObj) => peerObj.coordinator));
        }
    } catch (scanFailureErr) {
        if (showingCoordSearch && searchResultEl) {
            searchResultEl.textContent = `Coordinator search failed: ${scanFailureErr}`;
        }
    } finally {
        coordScanActive = false;
        if (findCoordBtn) findCoordBtn.disabled = false;
    }
}

/**
 * Render the client pairing lockout timer when attempts are exhausted.
 */
function updateLockoutNotice() {
    const lockoutBoxEl = document.getElementById('pairing-lockout');
    const isClientMode = !selectedRoleIsCoord();
    const secondsLeftNum = Math.max(0, Math.ceil((lockoutDeadlineMs - Date.now()) / 1000));
    const lockoutActive = isClientMode && secondsLeftNum > 0;
    if (!lockoutBoxEl) return;

    if (pairCodeInputEl) pairCodeInputEl.disabled = lockoutActive;
    if (applyRoleActionBtn) applyRoleActionBtn.disabled = lockoutActive;
    lockoutBoxEl.hidden = !lockoutActive;

    if (lockoutActive) {
        const minsRemaining = Math.floor(secondsLeftNum / 60);
        const secsPaddedStr = String(secondsLeftNum % 60).padStart(2, '0');
        lockoutBoxEl.replaceChildren();
        const headingStrongEl = document.createElement('strong');
        headingStrongEl.textContent = 'Too many incorrect pairing attempts.';
        const timerTextSpan = document.createElement('span');
        timerTextSpan.textContent = ` Try again in ${minsRemaining}:${secsPaddedStr}`;
        lockoutBoxEl.append(headingStrongEl, timerTextSpan);
        return;
    }

    if (lockoutDeadlineMs > 0 && secondsLeftNum === 0) lockoutDeadlineMs = 0;
    lockoutBoxEl.replaceChildren();
}

/**
 * Update the automatic registration retry countdown message once per second.
 */
function updateRetryNotice() {
    const retryTextEl = document.getElementById('registration-retry-message');
    if (!retryTextEl || lockoutDeadlineMs > Date.now() || retryDeadlineMs <= 0) return;
    const secondsLeftNum = Math.max(0, Math.ceil((retryDeadlineMs - Date.now()) / 1000));
    retryTextEl.textContent = secondsLeftNum > 0
        ? `Registration will retry automatically in ${secondsLeftNum} ${secondsLeftNum === 1 ? 'second' : 'seconds'}.`
        : 'Registration retrying now...';
}

/**
 * Render raw connection error details inside a collapsible disclosure block.
 */
function displayTechnicalError(rawErrorObj: unknown) {
    const helpContainerEl = document.getElementById('connection-help');
    if (!helpContainerEl) return;
    helpContainerEl.replaceChildren();
    const detailsNode = document.createElement('details');
    const summaryNode = document.createElement('summary');
    summaryNode.textContent = 'Technical details';
    const preNode = document.createElement('pre');
    preNode.textContent = String(rawErrorObj ?? 'No additional details.');
    detailsNode.append(summaryNode, preNode);
    helpContainerEl.append(detailsNode);
}

/**
 * Preview unsaved role selection state in the registration summary card.
 */
function previewPendingRole(wantsCoordinator: boolean) {
    const chosenRoleStr = roleDropdownEl?.value ?? '';
    const regSummaryEl = document.getElementById('registration-status');
    if (!chosenRoleStr && !localRunsCoord && !localNodeRegistered) {
        if (regSummaryEl) {
            populateMetadataRows(regSummaryEl, [
                ['Role', 'Not selected'],
                ['Device name', localPeerName || 'Unknown device'],
                ['Coordinator', 'Not selected'],
                ['Status', 'Select a role to continue'],
                ['Device ID', localPeerId || 'Not assigned'],
            ]);
        }
        return;
    }
    if (!roleFormDirty || !regSummaryEl) return;

    populateMetadataRows(regSummaryEl, [
        ['Role', wantsCoordinator ? 'Coordinator' : 'Client'],
        ['Device name', localPeerName || 'Unknown device'],
        ['Coordinator', wantsCoordinator ? (localBindAddress || 'Not started') : (coordAddrInputEl?.value.trim() || 'Not selected')],
        ['Status', wantsCoordinator ? 'Not started — click Start Coordinator' : 'Not connected — enter the pairing code and click Connect'],
        ['Device ID', localPeerId || 'Not assigned'],
    ]);
}

/**
 * Synchronize visibility and enabled state for all Connections tab cards.
 */
function syncRoleControls(wantsCoordinator: boolean) {
    const chosenRoleStr = roleDropdownEl?.value ?? '';
    const hasSelectedRole = chosenRoleStr === 'client' || chosenRoleStr === 'coordinator';
    const clientSetupCard = document.getElementById('client-connection-controls');
    const clientFieldsBox = document.getElementById('client-pairing-fields');
    const manualToggleBtn = document.getElementById('toggle-manual-coordinator-button');
    const returnSearchBtn = document.getElementById('change-coordinator-button');
    const clientJoinedCard = document.getElementById('client-connected-panel');
    const clientJoinedTitle = document.getElementById('client-connected-title');
    const clientJoinedSub = document.getElementById('client-connected-subtitle');
    const clientJoinedMeta = document.getElementById('client-connected-details');
    const disconnectBtnEl = document.querySelector<HTMLButtonElement>('#disconnect-coordinator-button');
    const reconnectBtnEl = document.querySelector<HTMLButtonElement>('#reconnect-coordinator-button');
    const coordStartCard = document.getElementById('coordinator-start-card');
    const coordPairingCard = document.getElementById('coordinator-pairing-controls');

    const coordSessionLive = hasSelectedRole && wantsCoordinator && localRunsCoord && !roleFormDirty;
    const clientHasIdentity = Boolean(localPeerId) && Boolean(boundCoordAddress);
    const clientJoinedVisible = hasSelectedRole && !wantsCoordinator && !roleFormDirty && (
        currentRegState === 'registered'
        || currentRegState === 'disconnected'
        || (clientHasIdentity && (
            currentRegState === 'registering'
            || currentRegState === 'reconnecting'
            || currentRegState === 'reconnect-failed'
        ))
    );
    const pairingInputsVisible = hasSelectedRole && !wantsCoordinator && !clientJoinedVisible && (
        manualFieldsVisible
        || Boolean(coordAddrInputEl?.value.trim())
        || ['pairing-required', 'registering', 'reconnecting'].includes(currentRegState)
    );

    // Toggle top-level connection columns and cards.
    const setupColumnEl = document.querySelector<HTMLElement>('.setup-column');
    const summarySectionEl = document.querySelector<HTMLElement>('.connection-summary');
    const devicesSectionEl = document.querySelector<HTMLElement>('.registered-devices-section');
    if (setupColumnEl) setupColumnEl.hidden = !hasSelectedRole;
    if (summarySectionEl) summarySectionEl.hidden = !hasSelectedRole;
    if (devicesSectionEl) devicesSectionEl.hidden = !hasSelectedRole;
    if (clientSetupCard) clientSetupCard.hidden = !hasSelectedRole || wantsCoordinator || clientJoinedVisible;

    const findCoordBtn = document.getElementById('find-coordinator-button');
    const searchResultEl = document.getElementById('coordinator-search-results');
    if (findCoordBtn) findCoordBtn.hidden = pairingInputsVisible;
    if (searchResultEl) searchResultEl.hidden = pairingInputsVisible;
    if (clientFieldsBox) clientFieldsBox.hidden = !pairingInputsVisible;
    if (manualToggleBtn) manualToggleBtn.hidden = pairingInputsVisible;
    if (returnSearchBtn) returnSearchBtn.hidden = !pairingInputsVisible;
    if (clientJoinedCard) clientJoinedCard.hidden = !clientJoinedVisible;
    if (coordStartCard) coordStartCard.hidden = !hasSelectedRole || !wantsCoordinator || coordSessionLive;
    if (coordPairingCard) coordPairingCard.hidden = !coordSessionLive;

    // Populate coordinator setup preview fields when not actively edited.
    const addrPreviewEl = document.getElementById('coordinator-address-preview');
    if (addrPreviewEl) addrPreviewEl.textContent = localBindAddress || 'Detecting...';
    const customNameInputEl = document.querySelector<HTMLInputElement>('#coordinator-custom-name');
    if (customNameInputEl && document.activeElement !== customNameInputEl && !customNameInputEl.dataset.userEdited) {
        customNameInputEl.value = localPeerName || '';
    }
    const discoverableCheckEl = document.querySelector<HTMLInputElement>('#coordinator-discoverable');
    if (discoverableCheckEl && !discoverableCheckEl.dataset.userEdited) {
        discoverableCheckEl.checked = coordDiscoverFlag;
    }

    // Lock role switching while an active client registration or coordinator session is live.
    const lockedAsClient = !localRunsCoord && (localNodeRegistered || currentRegState === 'registered');
    const lockedAsCoord = localRunsCoord;
    const roleSwitchLocked = lockedAsClient || lockedAsCoord;
    if (roleDropdownEl) {
        roleDropdownEl.value = hasSelectedRole ? (wantsCoordinator ? 'coordinator' : 'client') : '';
        roleDropdownEl.disabled = roleSwitchLocked;
        const coordOptionEl = roleDropdownEl.querySelector<HTMLOptionElement>('option[value="coordinator"]');
        if (coordOptionEl) coordOptionEl.disabled = lockedAsClient;
        roleDropdownEl.title = lockedAsClient
            ? 'Disconnect or Forget your current coordinator before switching to Coordinator mode.'
            : lockedAsCoord
                ? 'End Coordinator Session before switching roles.'
                : '';
    }

    const roleHintEl = document.getElementById('node-role-hint');
    if (roleHintEl) {
        roleHintEl.textContent = !hasSelectedRole
            ? 'Choose Client to pair with a coordinator, or Coordinator to host a sync group.'
            : lockedAsClient
                ? 'Disconnect or Forget your current coordinator before switching to Coordinator.'
                : lockedAsCoord
                    ? 'End Coordinator Session before switching to Client or changing role.'
                    : wantsCoordinator
                        ? 'Manages device registry, pairing window, and chunk inventory.'
                        : 'Pairs with a coordinator using mutual TLS certificates.';
    }

    const roleBarEl = document.getElementById('role-selector-bar');
    if (roleBarEl) {
        roleBarEl.classList.toggle('is-coordinator', hasSelectedRole && wantsCoordinator);
        roleBarEl.classList.toggle('is-client', hasSelectedRole && !wantsCoordinator);
        roleBarEl.classList.toggle('is-locked', roleSwitchLocked);
    }

    const rolePillEl = document.getElementById('node-role-badge');
    if (rolePillEl) {
        rolePillEl.classList.toggle('is-coordinator', hasSelectedRole && wantsCoordinator);
        rolePillEl.classList.toggle('is-client', hasSelectedRole && !wantsCoordinator);
        rolePillEl.textContent = !hasSelectedRole
            ? 'Select a role'
            : lockedAsClient
                ? 'Client · Locked'
                : lockedAsCoord
                    ? 'Coordinator · Locked'
                    : wantsCoordinator
                        ? 'Coordinator'
                        : 'Client';
    }
    if (coordAddrInputEl) coordAddrInputEl.disabled = wantsCoordinator;

    // Update the connected-client status card when paired or reconnecting.
    if (clientJoinedVisible) {
        const isPausedState = currentRegState === 'disconnected';
        const isFailedReconnect = currentRegState === 'reconnect-failed';
        const isConnectingState = currentRegState === 'registering' || currentRegState === 'reconnecting';
        if (clientJoinedTitle) {
            clientJoinedTitle.textContent = isPausedState
                ? 'Disconnected from coordinator'
                : isFailedReconnect
                    ? 'Reconnecting failed'
                    : isConnectingState
                        ? 'Reconnecting to coordinator...'
                        : 'Connected to coordinator';
        }
        if (clientJoinedSub) {
            clientJoinedSub.textContent = isPausedState
                ? 'Connection is paused. Saved registration data is intact so you can reconnect anytime.'
                : isFailedReconnect
                    ? 'Could not reach the coordinator after 3 attempts. Click Reconnect to try again.'
                    : isConnectingState
                        ? 'Connecting with your saved mTLS registration...'
                        : 'This device is paired with mTLS and ready to sync.';
        }
        if (clientJoinedMeta) {
            populateMetadataRows(clientJoinedMeta, [
                ['Coordinator', boundCoordAddress || 'Unknown'],
                ['Device ID', localPeerId || 'Assigned'],
                ['Status', isPausedState ? 'Disconnected (saved)' : isFailedReconnect ? 'Reconnecting failed' : isConnectingState ? 'Reconnecting...' : 'Connected (mTLS)'],
            ]);
        }
        if (disconnectBtnEl) {
            disconnectBtnEl.hidden = isPausedState || isFailedReconnect;
            disconnectBtnEl.disabled = isConnectingState;
        }
        if (reconnectBtnEl) {
            reconnectBtnEl.hidden = !(isPausedState || isFailedReconnect);
            reconnectBtnEl.disabled = isConnectingState;
        }
    }

    // Reposition the primary Connect / Start Coordinator button into the active card.
    if (applyRoleActionBtn) {
        applyRoleActionBtn.textContent = wantsCoordinator ? 'Start Coordinator' : 'Connect';
        applyRoleActionBtn.hidden = wantsCoordinator
            ? (!hasSelectedRole || coordSessionLive)
            : (!hasSelectedRole || !pairingInputsVisible || clientJoinedVisible);
        if (wantsCoordinator && coordStartCard && applyRoleActionBtn.parentElement !== coordStartCard) {
            coordStartCard.append(applyRoleActionBtn);
        } else if (!wantsCoordinator) {
            const clientActionsBox = document.querySelector('.client-pairing-actions');
            if (clientActionsBox && applyRoleActionBtn.parentElement !== clientActionsBox) {
                clientActionsBox.prepend(applyRoleActionBtn);
            }
        }
    }
    previewPendingRole(wantsCoordinator);
}

/**
 * Update the coordinator pairing code countdown display every second.
 */
function updatePairingTimer() {
    const codeHeadingEl = document.getElementById('pairing-code-display');
    const countdownSpanEl = document.getElementById('pairing-countdown');
    const stopPairBtn = document.querySelector<HTMLButtonElement>('#stop-pairing-button');
    if (!codeHeadingEl || !countdownSpanEl || !currentPairCode || pairingDeadlineMs <= 0) {
        if (stopPairBtn) {
            stopPairBtn.classList.add('is-hidden-slot');
            stopPairBtn.disabled = true;
        }
        return;
    }

    const secondsLeftNum = Math.max(0, Math.ceil((pairingDeadlineMs - Date.now()) / 1000));
    if (secondsLeftNum === 0) {
        codeHeadingEl.textContent = 'Pairing closed';
        countdownSpanEl.textContent = 'Code expired. Create another code when the client is ready.';
        currentPairCode = '';
        pairingDeadlineMs = 0;
        if (stopPairBtn) {
            stopPairBtn.classList.add('is-hidden-slot');
            stopPairBtn.disabled = true;
        }
        return;
    }

    if (stopPairBtn) {
        stopPairBtn.classList.remove('is-hidden-slot');
        stopPairBtn.disabled = false;
    }
    const minsRemaining = Math.floor(secondsLeftNum / 60);
    const secsPaddedStr = String(secondsLeftNum % 60).padStart(2, '0');
    codeHeadingEl.textContent = currentPairCode.replace(/(\d{3})(\d{3})/, '$1 $2');
    countdownSpanEl.textContent = `${minsRemaining}:${secsPaddedStr} remaining`;
}

/**
 * Fetch the active coordinator pairing status from Go.
 */
async function syncPairingWindow() {
    const codeHeadingEl = document.getElementById('pairing-code-display');
    const countdownSpanEl = document.getElementById('pairing-countdown');
    if (!codeHeadingEl || !countdownSpanEl) return;
    const stopPairBtn = document.querySelector<HTMLButtonElement>('#stop-pairing-button');

    try {
        const pairingStatusObj = await GetCoordinatorPairingStatus();
        if (!pairingStatusObj.active) {
            currentPairCode = '';
            pairingDeadlineMs = 0;
            codeHeadingEl.textContent = 'Pairing closed';
            countdownSpanEl.textContent = 'Create a code when the client is ready.';
            if (stopPairBtn) {
                stopPairBtn.classList.add('is-hidden-slot');
                stopPairBtn.disabled = true;
            }
            return;
        }
        currentPairCode = pairingStatusObj.code ?? '';
        pairingDeadlineMs = pairingStatusObj.expiresAt ? new Date(pairingStatusObj.expiresAt).getTime() : 0;
        updatePairingTimer();
    } catch (pairQueryErr) {
        if (stopPairBtn) {
            stopPairBtn.classList.add('is-hidden-slot');
            stopPairBtn.disabled = true;
        }
        codeHeadingEl.textContent = 'Pairing unavailable';
        countdownSpanEl.textContent = describeConnectionFailure(pairQueryErr);
    }
}

/**
 * Update the sidebar connection dot, warning banner, and initial tab choice.
 */
function syncConnectionBanner(regStatusPayload: Awaited<ReturnType<typeof GetRegistrationStatus>>) {
    const navStatusDotEl = document.getElementById('connection-tab-status');
    const warningBannerEl = document.getElementById('connection-banner');
    const warningTextEl = document.getElementById('connection-banner-message');
    navStatusDotEl?.classList.toggle('status-online', regStatusPayload.registered);
    navStatusDotEl?.classList.toggle('status-attention', !regStatusPayload.registered);

    if (warningBannerEl) warningBannerEl.hidden = regStatusPayload.registered;
    if (warningTextEl && !regStatusPayload.registered) {
        warningTextEl.textContent = regStatusPayload.state === 'revoked'
            ? 'This registration was removed. Pair the device again in Connections.'
            : regStatusPayload.state === 'pairing-required'
                ? 'Enter a valid pairing code in Connections before syncing.'
                : 'Finish connection setup before syncing files.';
    }

    if (!initialTabChosen) {
        activatePrimaryTab(regStatusPayload.registered ? 'sync' : 'connections');
        initialTabChosen = true;
    }
}

/**
 * Render the device registration summary card and retry/error details.
 */
function drawRegistrationSummary(
    summaryContainerEl: HTMLElement,
    regStatusPayload: Awaited<ReturnType<typeof GetRegistrationStatus>>,
) {
    syncConnectionBanner(regStatusPayload);
    remainingPairTries = regStatusPayload.pairingAttemptsRemaining ?? 5;
    lockoutDeadlineMs = regStatusPayload.pairingBlockedUntil
        ? new Date(regStatusPayload.pairingBlockedUntil).getTime()
        : 0;
    retryDeadlineMs = !regStatusPayload.registered && regStatusPayload.retryInSeconds > 0
        ? Date.now() + regStatusPayload.retryInSeconds * 1000
        : 0;
    updateLockoutNotice();

    const stateLabelLookup: Record<string, string> = {
        'not-configured': regStatusPayload.coordinator
            ? 'Not started — click Start Coordinator'
            : 'Not connected — choose a coordinator',
        'pairing-required': lockoutDeadlineMs > Date.now()
            ? 'Registration temporarily blocked'
            : remainingPairTries < 5
                ? `Incorrect pairing code — ${remainingPairTries} attempts remaining`
                : 'Pairing required — enter a new code and click Connect',
        'registering': 'Registering with the coordinator',
        'registered': 'Securely connected (mTLS)',
        'reconnecting': regStatusPayload.retryInSeconds > 0
            ? `Coordinator unavailable — retrying in ${regStatusPayload.retryInSeconds} seconds`
            : 'Coordinator unavailable — retrying',
        'revoked': 'Registration removed — pair this device again',
        'disconnected': 'Disconnected — registration data kept',
        'reconnect-failed': 'Reconnecting failed — coordinator unreachable',
    };

    const chosenRoleStr = document.querySelector<HTMLSelectElement>('#node-role-select')?.value ?? '';
    const hasChosenRole = chosenRoleStr === 'client' || chosenRoleStr === 'coordinator';
    const roleDisplayText = !hasChosenRole && regStatusPayload.state === 'not-configured'
        ? 'Not selected'
        : regStatusPayload.coordinator ? 'Coordinator' : 'Client';
    const statusDisplayText = !hasChosenRole && regStatusPayload.state === 'not-configured'
        ? 'Select a role to continue'
        : stateLabelLookup[regStatusPayload.state]
            ?? (regStatusPayload.lastError ? describeConnectionFailure(regStatusPayload.lastError) : 'Connecting');

    populateMetadataRows(summaryContainerEl, [
        ['Role', roleDisplayText],
        ['Device name', regStatusPayload.deviceName || 'Unknown device'],
        ['Coordinator', regStatusPayload.coordinator ? regStatusPayload.coordinatorAddress || 'This device' : regStatusPayload.coordinatorAddress || 'Not selected'],
        ['Status', statusDisplayText],
        ['Device ID', regStatusPayload.deviceId || 'Not assigned'],
    ]);

    const helpContainerEl = document.getElementById('connection-help');
    if (!helpContainerEl) return;
    helpContainerEl.replaceChildren();
    const shouldShowRetry = !regStatusPayload.registered
        && regStatusPayload.configured
        && regStatusPayload.state !== 'not-configured'
        && regStatusPayload.state !== 'disconnected'
        && regStatusPayload.state !== 'reconnect-failed'
        && Boolean(regStatusPayload.lastError);
    if (!shouldShowRetry) return;

    const retryParagraphEl = document.createElement('p');
    retryParagraphEl.id = 'registration-retry-message';
    retryParagraphEl.textContent = lockoutDeadlineMs > Date.now()
        ? 'Registration is paused until the lockout timer reaches zero.'
        : regStatusPayload.state === 'pairing-required' || regStatusPayload.state === 'revoked'
            ? 'Automatic registration is paused until a new pairing code is submitted.'
            : regStatusPayload.retryInSeconds > 0
                ? `Registration will retry automatically in about ${regStatusPayload.retryInSeconds} seconds.`
                : 'Registration will retry automatically.';
    const detailsNode = document.createElement('details');
    const summaryNode = document.createElement('summary');
    summaryNode.textContent = 'Technical details';
    const errorPreNode = document.createElement('pre');
    errorPreNode.textContent = regStatusPayload.lastError;
    detailsNode.append(summaryNode, errorPreNode);
    helpContainerEl.append(retryParagraphEl, detailsNode);
    updateRetryNotice();
}

/**
 * Poll Go registration status and registered peers and update the UI.
 */
async function pollRegistrationState() {
    if (!backendGoReady()) {
        localNodeRegistered = false;
        const regSummaryEl = document.getElementById('registration-status');
        if (regSummaryEl) regSummaryEl.textContent = 'Run via FileSync.exe or wails dev to connect to coordinator.';
        const sidebarNameEl = document.getElementById('sidebar-device-name');
        const sidebarAddrEl = document.getElementById('sidebar-device-address');
        if (sidebarNameEl) sidebarNameEl.textContent = 'Local Preview';
        if (sidebarAddrEl) sidebarAddrEl.textContent = 'Offline mode';
        const warningBannerEl = document.getElementById('connection-banner');
        if (warningBannerEl) warningBannerEl.hidden = false;
        const emptyBoxEl = document.getElementById('file-empty-state');
        const scrollBoxEl = document.getElementById('file-table-scroll');
        if (scrollBoxEl) scrollBoxEl.hidden = true;
        if (emptyBoxEl) emptyBoxEl.hidden = false;
        const listStatusEl = document.getElementById('file-list-status');
        if (listStatusEl) listStatusEl.textContent = '0 files in Synced Files';
        rebuildPeerPicker([]);
        syncActionAvailability();
        return;
    }

    if (statusPollBusy) return;
    statusPollBusy = true;
    const regSummaryEl = document.getElementById('registration-status');

    try {
        const regStatusPayload = await GetRegistrationStatus();
        localPeerId = regStatusPayload.deviceId;
        localPeerName = regStatusPayload.deviceName;
        localBindAddress = regStatusPayload.localAddress;
        localRunsCoord = regStatusPayload.coordinator;
        localNodeRegistered = regStatusPayload.registered;
        currentRegState = regStatusPayload.state || 'not-configured';
        boundCoordAddress = regStatusPayload.coordinatorAddress || '';
        coordDiscoverFlag = (regStatusPayload as { discoverable?: boolean }).discoverable ?? true;

        // Emit a system log entry only when the registration state transition changes.
        const currentDigestStr = [
            regStatusPayload.coordinator ? 'coordinator' : 'client',
            regStatusPayload.configured ? 'configured' : 'not-configured',
            regStatusPayload.registered ? 'registered' : 'not-registered',
            regStatusPayload.state || '',
        ].join(':');
        if (currentDigestStr !== previousRegDigest) {
            previousRegDigest = currentDigestStr;
            const roleTitleStr = regStatusPayload.coordinator ? 'Coordinator' : 'Client';
            if (regStatusPayload.registered) {
                appendSystemLog('info', `${roleTitleStr} registration is active and authenticated`);
            } else if (regStatusPayload.configured) {
                appendSystemLog('warn', `${roleTitleStr} registration is configured but not connected`);
            } else {
                appendSystemLog('info', `${roleTitleStr} role selected; registration is not configured`);
            }
        }

        const sidebarNameEl = document.getElementById('sidebar-device-name');
        const sidebarAddrEl = document.getElementById('sidebar-device-address');
        const sidebarRoleEl = document.getElementById('sidebar-role');
        const navStatusDotEl = document.getElementById('connection-tab-status');
        if (sidebarNameEl) sidebarNameEl.textContent = regStatusPayload.deviceName || 'This device';
        if (sidebarAddrEl) sidebarAddrEl.textContent = regStatusPayload.localAddress || 'Address unavailable';
        if (sidebarRoleEl) sidebarRoleEl.textContent = regStatusPayload.coordinator ? 'Coordinator' : 'Client';
        if (navStatusDotEl) {
            navStatusDotEl.classList.toggle('status-online', regStatusPayload.registered);
            navStatusDotEl.classList.toggle('status-attention', !regStatusPayload.registered && regStatusPayload.configured);
        }

        if (!roleFormHydrated && !roleFormDirty && roleDropdownEl && coordAddrInputEl) {
            const roleIsKnown = regStatusPayload.coordinator
                || regStatusPayload.configured
                || regStatusPayload.registered
                || (regStatusPayload.state && regStatusPayload.state !== 'not-configured');
            roleDropdownEl.value = roleIsKnown ? (regStatusPayload.coordinator ? 'coordinator' : 'client') : '';
            coordAddrInputEl.value = '';
            coordAddrInputEl.disabled = regStatusPayload.coordinator;
        }

        const chosenRoleStr = roleDropdownEl?.value || '';
        const coordModeActive = roleFormDirty
            ? chosenRoleStr === 'coordinator'
            : (chosenRoleStr === 'coordinator' || regStatusPayload.coordinator);
        syncRoleControls(coordModeActive);
        roleFormHydrated = true;

        if (regSummaryEl) {
            drawRegistrationSummary(regSummaryEl, regStatusPayload);
            previewPendingRole(coordModeActive);
        }
        if ((!regStatusPayload.configured || !regStatusPayload.registered) && !showingCoordSearch) {
            populatePeerDirectory([]);
        }
        if (regStatusPayload.configured && regStatusPayload.registered && !showingCoordSearch) {
            const remotePeerList = await GetRegisteredDevices();
            if (!showingCoordSearch) populatePeerDirectory(remotePeerList);
        }
        if (regStatusPayload.registered && !regStatusPayload.coordinator && pairCodeInputEl) {
            pairCodeInputEl.value = '';
        }
        if (regStatusPayload.coordinator) await syncPairingWindow();
    } catch (pollErr) {
        localNodeRegistered = false;
        const readableErrStr = describeConnectionFailure(pollErr);
        const errorDigestStr = `error:${readableErrStr}`;
        if (errorDigestStr !== previousRegDigest) {
            previousRegDigest = errorDigestStr;
            appendSystemLog('error', `Registration: ${readableErrStr}`);
        }
        if (regSummaryEl) regSummaryEl.textContent = readableErrStr;
        displayTechnicalError(pollErr);
        if (!showingCoordSearch) {
            targetPeerAddress = null;
            if (peerListContainerEl) {
                peerListContainerEl.textContent = isLocalStartupFailure(pollErr)
                    ? 'Registered devices are unavailable because local registration failed to start.'
                    : 'Coordinator unavailable. Registration will retry automatically.';
                watchPeerCardHeights();
            }
        }
        syncActionAvailability();
    } finally {
        statusPollBusy = false;
        syncActionAvailability();
    }
}

/**
 * Switch the local node into Client mode via Go.
 */
async function enterClientMode() {
    if (applyRoleActionBtn) applyRoleActionBtn.disabled = true;
    try {
        await SwitchToClientMode();
        roleFormDirty = false;
        showingCoordSearch = false;
        if (pairCodeInputEl) pairCodeInputEl.value = '';
        await pollRegistrationState();
    } catch (switchErr) {
        if (roleDropdownEl) roleDropdownEl.value = 'coordinator';
        syncRoleControls(true);
        const regSummaryEl = document.getElementById('registration-status');
        if (regSummaryEl) regSummaryEl.textContent = describeConnectionFailure(switchErr);
        displayTechnicalError(switchErr);
    } finally {
        if (applyRoleActionBtn) applyRoleActionBtn.disabled = false;
    }
}

/**
 * Render one backend transfer-progress update in the active transfer card.
 */
function updateProgressCard(progressPayload: OutgoingProgressPayload) {
    if (
        runningTransferJob?.fileName !== progressPayload.fileName
        || runningTransferJob.address !== progressPayload.address
        || runningTransferJob.cancellation
    ) {
        return;
    }

    const priorProgressObj = runningTransferJob.lastProgress;
    runningTransferJob.lastProgress = progressPayload;
    const isPreparingPhase = progressPayload.phase === 'Preparing';
    const doneBytesNum = isPreparingPhase ? (progressPayload.bytesPrepared ?? 0) : progressPayload.bytesSent;
    const progressPctNum = progressPayload.totalBytes > 0
        ? Math.min(100, Math.round((doneBytesNum / progressPayload.totalBytes) * 100))
        : progressPayload.totalChunks > 0
            ? Math.min(100, Math.round((progressPayload.chunksSent / progressPayload.totalChunks) * 100))
            : 0;

    if (activeCardPanelEl) activeCardPanelEl.hidden = false;
    if (activeCardListEl) activeCardListEl.hidden = false;
    if (cancelTransferBtn) cancelTransferBtn.disabled = false;
    if (pauseTransferBtn && progressPayload.phase !== 'Sending chunks') pauseTransferBtn.disabled = true;
    if (pauseTransferBtn && progressPayload.phase === 'Sending chunks' && priorProgressObj?.phase !== progressPayload.phase) {
        pauseTransferBtn.disabled = false;
    }
    if (activeCardTitleEl) activeCardTitleEl.textContent = `${progressPayload.phase}: ${progressPayload.fileName}`;

    if (activeCardDetailEl) {
        if (isPreparingPhase) {
            const stepLabelStr = progressPayload.preparationStep ?? 'Starting transfer';
            activeCardDetailEl.textContent = progressPayload.totalBytes > 0
                ? `${stepLabelStr} · ${formatProgressBytes(doneBytesNum)} of ${formatProgressBytes(progressPayload.totalBytes)}`
                : stepLabelStr;
        } else {
            activeCardDetailEl.textContent = progressPayload.totalChunks > 0
                ? `${progressPayload.chunksSent} of ${progressPayload.totalChunks} chunks · ${formatProgressBytes(progressPayload.bytesSent)} of ${formatProgressBytes(progressPayload.totalBytes)}`
                : `${formatProgressBytes(progressPayload.bytesSent)} transferred`;
        }
    }

    if (activeCardFillEl) activeCardFillEl.style.width = `${progressPctNum}%`;
    if (activeCardTrackEl) activeCardTrackEl.setAttribute('aria-valuenow', String(progressPctNum));
    if (priorProgressObj && priorProgressObj.phase !== progressPayload.phase && recentActivityEl) {
        recentActivityEl.textContent = `${progressPayload.fileName}: ${progressPayload.phase}.`;
    }
}

/**
 * Render queued waiting cards beneath the active transfer card.
 */
function renderWaitingCards() {
    if (!activeCardListEl || !waitingCardStackEl) return;
    const waitingItems = pendingQueueItems.filter((queueEntry) => queueEntry.state === 'Queued');
    waitingCardStackEl.replaceChildren(...waitingItems.map((queueEntry) => {
        const cardShellEl = document.createElement('div');
        cardShellEl.className = 'transfer-progress-panel transfer-progress-panel-queued';
        const copyRowEl = document.createElement('div');
        copyRowEl.className = 'transfer-progress-copy';
        const titleEl = document.createElement('strong');
        titleEl.textContent = queueEntry.label;
        titleEl.title = queueEntry.label;
        const statusEl = document.createElement('span');
        statusEl.textContent = 'Queued';
        const trackEl = document.createElement('div');
        trackEl.className = 'transfer-progress-track';
        copyRowEl.append(titleEl, statusEl);
        cardShellEl.append(copyRowEl, trackEl);
        return cardShellEl;
    }));
    activeCardListEl.hidden = waitingItems.length === 0 && activeCardPanelEl?.hidden !== false;
}

/**
 * Refresh the expandable transfer queue summary list.
 */
function refreshTransferQueue() {
    renderWaitingCards();
    if (!historyDetailsEl || !historyListEl || !historySummaryEl) return;
    const combinedQueueItems = [...completedQueueItems, ...pendingQueueItems];
    historyDetailsEl.hidden = combinedQueueItems.length === 0;
    historySummaryEl.textContent = combinedQueueItems.length === 1
        ? '1 transfer'
        : `${combinedQueueItems.length} transfers`;
    const savedScrollPos = historyListEl.scrollTop;
    historyListEl.replaceChildren(...combinedQueueItems.map((queueEntry) => {
        const listRowEl = document.createElement('li');
        const nameSpanEl = document.createElement('span');
        const stateSpanEl = document.createElement('span');
        nameSpanEl.textContent = queueEntry.label;
        nameSpanEl.title = queueEntry.label;
        stateSpanEl.textContent = queueEntry.state;
        listRowEl.append(nameSpanEl, stateSpanEl);
        return listRowEl;
    }));
    historyListEl.scrollTop = savedScrollPos;
}

/**
 * Update a queued transfer item's state and move finished jobs to history.
 */
function transitionQueueItem(jobLabelStr: string, nextStateVal: Exclude<QueuedTransferItem['state'], 'Queued'>) {
    const matchedIdx = pendingQueueItems.findIndex((queueEntry) => queueEntry.label === jobLabelStr);
    const matchedJob = pendingQueueItems[matchedIdx];
    if (!matchedJob) return;
    matchedJob.state = nextStateVal;
    if (nextStateVal !== 'Sending') {
        pendingQueueItems.splice(matchedIdx, 1);
        completedQueueItems.unshift(matchedJob);
    }
    refreshTransferQueue();
}

/**
 * Toggle transfer-in-progress state and reset pause/cancel controls when idle.
 */
function markTransferActive(busyFlagVal: boolean) {
    transferBusyFlag = busyFlagVal;
    if (!busyFlagVal) {
        transferPausedFlag = false;
        if (pauseTransferBtn) {
            pauseTransferBtn.textContent = 'Pause';
            pauseTransferBtn.disabled = true;
        }
        if (cancelTransferBtn) cancelTransferBtn.disabled = true;
    }
    syncActionAvailability();
}

/**
 * Enable or disable sync, pull, reconstruct, and auto-sync controls.
 */
function syncActionAvailability() {
    const anyFileChosen = chosenEntryPaths.size > 0;
    const destinationSet = Boolean(targetPeerAddress);
    const singlePeerSet = destinationSet && targetPeerId !== '__all__';
    const canSend = !transferBusyFlag && localNodeRegistered && anyFileChosen && destinationSet;
    const canPull = !transferBusyFlag && localNodeRegistered && anyFileChosen && singlePeerSet;
    const canRebuild = !transferBusyFlag && anyFileChosen;

    const buttonSpecs: Array<[string, boolean, string]> = [
        ['sync-now-button', canSend, canSend ? 'Sync the selected files' : 'Select file(s), connect this device, and choose an online destination'],
        ['send-whole-file-button', canSend, canSend ? 'Send the selected files as whole-file benchmarks' : 'Select file(s), connect this device, and choose an online destination'],
        ['pull-file-button', canPull, canPull ? 'Pull selected files from the chosen peer' : 'Select file(s) and one specific online peer'],
        ['reconstruct-file-button', canRebuild, canRebuild ? 'Reconstruct and verify selected files' : 'Select file(s) to reconstruct and verify'],
    ];

    for (const [buttonDomId, enabledState, tooltipText] of buttonSpecs) {
        const targetBtnEl = document.querySelector<HTMLButtonElement>(`#${buttonDomId}`);
        if (!targetBtnEl) continue;
        targetBtnEl.disabled = !enabledState;
        targetBtnEl.title = tooltipText;
    }

    if (autoSyncToggleEl) {
        autoSyncToggleEl.disabled = !backendGoReady();
        const toggleHintStr = singlePeerSet
            ? 'Enable auto-sync for the selected device'
            : 'Enable auto-sync for all online peers';
        autoSyncToggleEl.title = toggleHintStr;
        const parentLabelEl = autoSyncToggleEl.labels?.[0];
        if (parentLabelEl) parentLabelEl.title = toggleHintStr;
    }
}

/**
 * Highlight the active chunk-size pill and refresh the file list when changed.
 */
function displayChunkSize(chunkSizeBytesVal: number) {
    const didChange = chunkSizeBytesVal !== activeChunkBytes;
    activeChunkBytes = chunkSizeBytesVal;
    if (chunkSizeBadgeEl) chunkSizeBadgeEl.textContent = `Chunk: ${formatBlockLabel(chunkSizeBytesVal)}`;
    chunkPresetBtns.forEach((pillBtnEl) => {
        pillBtnEl.classList.toggle('is-active', Number(pillBtnEl.dataset.chunkSize) === chunkSizeBytesVal);
    });
    if (didChange) {
        void reloadWorkspaceFiles();
    }
}

/**
 * Save a newly chosen fixed chunk size to the Go backend.
 */
async function updateChunkSetting(chunkSizeBytesVal: number) {
    try {
        await SetChunkSize(chunkSizeBytesVal);
        displayChunkSize(chunkSizeBytesVal);
        window.dispatchEvent(new CustomEvent('filesync-settings-changed'));
        if (recentActivityEl) {
            recentActivityEl.textContent = `Fixed chunk size set to ${chunkSizeBytesVal} bytes (${Math.round(chunkSizeBytesVal / 1024)} KiB).`;
        }
    } catch (chunkErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Cannot update chunk size: ${chunkErr}`;
    }
}

/**
 * Persist the auto-sync checkbox state and active destination to Go.
 */
async function saveAutoSyncSetting() {
    if (!autoSyncToggleEl || !backendGoReady()) return;
    const syncTargetArg = targetPeerId === '__all__' ? 'all' : (targetPeerAddress ?? 'all');
    try {
        await SetAutoSync(autoSyncToggleEl.checked, syncTargetArg);
    } catch (autoSyncErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Could not update auto-sync: ${autoSyncErr}`;
    }
}

/**
 * Fetch saved chunk-size and auto-sync settings from Go.
 */
async function syncSettingsReadout() {
    if (!backendGoReady()) return;
    try {
        const [savedChunkVal, savedAutoVal] = await Promise.all([GetChunkSize(), GetAutoSync()]);
        displayChunkSize(savedChunkVal);
        if (autoSyncToggleEl) autoSyncToggleEl.checked = savedAutoVal;
    } catch {
        // Ignore transient startup read failures.
    }
}

/**
 * Expand selected folders into unique regular file paths for transfers.
 */
function flattenSelectedFiles(): string[] {
    const uniqueFilePaths = new Set<string>();
    const directorySet = new Set(cachedFileEntries.filter((entryObj) => entryObj.isDir).map((entryObj) => entryObj.name));
    for (const selectedPathStr of chosenEntryPaths) {
        if (directorySet.has(selectedPathStr)) {
            const folderPrefixStr = `${selectedPathStr}/`;
            for (const entryObj of cachedFileEntries) {
                if (!entryObj.isDir && entryObj.name.startsWith(folderPrefixStr)) {
                    uniqueFilePaths.add(entryObj.name);
                }
            }
        } else {
            uniqueFilePaths.add(selectedPathStr);
        }
    }
    return [...uniqueFilePaths];
}

/**
 * Dispatch selected files to one peer or all online peers in incremental or whole-file mode.
 */
async function dispatchSelectedSync(useWholeFileMode: boolean) {
    if (transferBusyFlag) return;
    if (chosenEntryPaths.size === 0 || !targetPeerAddress) {
        if (recentActivityEl) recentActivityEl.textContent = 'Please select files and an online device first.';
        return;
    }

    let destinationTargets: { id: string; name: string; address: string }[] = [];
    try {
        const freshPeersList = await GetRegisteredDevices();
        if (targetPeerId === '__all__') {
            destinationTargets = freshPeersList
                .filter((peerObj) => peerObj.online && peerObj.id !== localPeerId)
                .map((peerObj) => ({ id: peerObj.id, name: peerObj.name || peerObj.id, address: formatPeerEndpoint(peerObj) }));
            if (destinationTargets.length === 0) {
                if (recentActivityEl) recentActivityEl.textContent = 'No online peers are available.';
                await pollRegistrationState();
                return;
            }
        } else if (targetPeerId) {
            const matchedPeer = freshPeersList.find((peerObj) => peerObj.id === targetPeerId);
            if (!matchedPeer?.online) {
                targetPeerId = null;
                targetPeerAddress = null;
                if (recentActivityEl) {
                    recentActivityEl.textContent = 'The selected device is offline. Refresh the device list and choose an online device.';
                }
                await pollRegistrationState();
                return;
            }
            destinationTargets = [{ id: matchedPeer.id, name: matchedPeer.name || matchedPeer.id, address: formatPeerEndpoint(matchedPeer) }];
        } else {
            destinationTargets = [{ id: '', name: targetPeerAddress, address: targetPeerAddress }];
        }
    } catch (lookupErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Cannot verify the selected device: ${describeConnectionFailure(lookupErr)}`;
        return;
    }

    const expandedFiles = flattenSelectedFiles();
    if (expandedFiles.length === 0) {
        if (recentActivityEl) recentActivityEl.textContent = 'The selected folder has no files to sync yet.';
        return;
    }

    const triggerBtnEl = useWholeFileMode ? sendWholeBtn : syncSelectedBtn;
    const triggerCaptionEl = triggerBtnEl?.querySelector<HTMLElement>('.btn-label');
    const savedCaptionStr = triggerCaptionEl?.textContent ?? triggerBtnEl?.textContent ?? '';
    const outcomeSummaryLines: string[] = [];
    const technicalErrorLines: string[] = [];
    transferPausedFlag = false;

    pendingQueueItems = destinationTargets.flatMap((peerTarget) => expandedFiles.map((fileRelPath) => ({
        label: destinationTargets.length > 1 ? `${fileRelPath} → ${peerTarget.name}` : fileRelPath,
        state: 'Queued',
    })));
    refreshTransferQueue();
    if (rawErrorDetailsEl) rawErrorDetailsEl.hidden = true;
    if (rawErrorTextEl) rawErrorTextEl.textContent = '';
    markTransferActive(true);
    if (pauseTransferBtn) pauseTransferBtn.disabled = false;
    if (triggerCaptionEl) triggerCaptionEl.textContent = useWholeFileMode ? 'Sending whole file...' : 'Syncing...';

    try {
        for (const peerTarget of destinationTargets) {
            const peerPrefixStr = destinationTargets.length > 1 ? `[${peerTarget.name}] ` : '';
            for (const [fileIndexNum, fileRelPath] of expandedFiles.entries()) {
                const jobQueueLabel = destinationTargets.length > 1 ? `${fileRelPath} → ${peerTarget.name}` : fileRelPath;
                transitionQueueItem(jobQueueLabel, 'Sending');
                if (recentActivityEl) {
                    recentActivityEl.textContent = [
                        ...outcomeSummaryLines,
                        `${peerPrefixStr}${fileIndexNum + 1}/${expandedFiles.length}: ${useWholeFileMode ? 'Sending' : 'Syncing'} ${fileRelPath}...`,
                    ].join('\n');
                }

                const activeJobRef: NonNullable<typeof runningTransferJob> = {
                    fileName: fileRelPath,
                    address: peerTarget.address,
                };
                runningTransferJob = activeJobRef;
                transferPausedFlag = false;
                if (pauseTransferBtn) {
                    pauseTransferBtn.textContent = 'Pause';
                    pauseTransferBtn.disabled = false;
                }
                updateProgressCard({
                    ...runningTransferJob,
                    phase: 'Preparing',
                    chunksSent: 0,
                    totalChunks: 0,
                    bytesSent: 0,
                    totalBytes: 0,
                });
                if (cancelTransferBtn) cancelTransferBtn.disabled = true;

                try {
                    const transferResult = useWholeFileMode
                        ? await SendWholeFileToPeer(peerTarget.address, fileRelPath)
                        : await SyncFileWithPeer(peerTarget.address, fileRelPath);
                    if (transferResult.keepLocal) {
                        outcomeSummaryLines.push(`${peerPrefixStr}${fileRelPath}: receiver kept its newer version. Use "Pull Selected from Peer" to fetch it.`);
                    } else if (transferResult.conflictFile) {
                        outcomeSummaryLines.push(`${peerPrefixStr}Conflict for ${fileRelPath}. Receiver kept its file; incoming copy: ${transferResult.conflictFile}`);
                    } else {
                        const verifiedSummary = useWholeFileMode
                            ? 'Whole file verified on receiver.'
                            : `Verified on receiver. Sent ${transferResult.chunksSent} of ${transferResult.totalChunks} chunks (${transferResult.chunkBytesSent} bytes of chunk data; excludes metadata and HTTP overhead).`;
                        outcomeSummaryLines.push(`${peerPrefixStr}${fileRelPath}: ${verifiedSummary}${transferResult.baseUpdated ? '' : ' Local file changed during transfer; latest edits are not confirmed synced.'}`);
                    }
                    transitionQueueItem(jobQueueLabel, 'Complete');
                } catch (sendErr) {
                    if (await activeJobRef.cancellation) {
                        outcomeSummaryLines.push(`${peerPrefixStr}${fileRelPath}: transfer cancelled.`);
                        transitionQueueItem(jobQueueLabel, 'Cancelled');
                    } else {
                        outcomeSummaryLines.push(`${peerPrefixStr}Failed to ${useWholeFileMode ? 'send' : 'sync'} ${fileRelPath}: ${describeTransferFailure(sendErr)}`);
                        technicalErrorLines.push(`${peerPrefixStr}${fileRelPath}: ${String(sendErr ?? 'Unknown transfer error')}`);
                        transitionQueueItem(jobQueueLabel, 'Failed');
                    }
                } finally {
                    await activeJobRef.cancellation;
                    runningTransferJob = null;
                    if (activeCardPanelEl) activeCardPanelEl.hidden = true;
                    renderWaitingCards();
                }
            }
        }
        await reloadWorkspaceFiles();
    } finally {
        markTransferActive(false);
        if (triggerCaptionEl) triggerCaptionEl.textContent = savedCaptionStr;
        if (recentActivityEl) recentActivityEl.textContent = outcomeSummaryLines.join('\n');
        if (technicalErrorLines.length > 0 && rawErrorDetailsEl && rawErrorTextEl) {
            rawErrorTextEl.textContent = technicalErrorLines.join('\n');
            rawErrorDetailsEl.hidden = false;
        }
    }
}

/**
 * Update selection state for a single entry and refresh counters.
 */
function updateEntrySelection(entryRelPath: string, shouldSelect: boolean) {
    if (!entryRelPath) return;
    if (shouldSelect) chosenEntryPaths.add(entryRelPath);
    else chosenEntryPaths.delete(entryRelPath);
    activeSelectionOrigin = 'Synced Files';
    syncSelectionDisplay();
}

/**
 * End left-button drag selection and suppress the trailing click event.
 */
function stopDragSelection() {
    if (!dragSelectActive) return;
    if (dragMovedRows) skipNextRowClick = true;
    dragSelectActive = false;
    dragAnchorPath = null;
    dragMovedRows = false;
    document.getElementById('synced-file-list')?.classList.remove('is-left-selecting');
}

/**
 * Verify that dragged entries can be moved into the target folder.
 */
function validateDropTarget(sourcePathsList: string[], destFolderPath: string): boolean {
    return sourcePathsList.some((sourcePathStr) =>
        sourcePathStr
        && sourcePathStr !== destFolderPath
        && resolveParentPath(sourcePathStr) !== destFolderPath
        && !destFolderPath.startsWith(`${sourcePathStr}/`),
    );
}

/**
 * Move valid dragged entries into a destination folder and refresh the view.
 */
async function relocateEntries(sourcePathsList: string[], destFolderPath: string) {
    const validSourcePaths = sourcePathsList.filter((sourcePathStr) =>
        sourcePathStr
        && sourcePathStr !== destFolderPath
        && resolveParentPath(sourcePathStr) !== destFolderPath
        && !destFolderPath.startsWith(`${sourcePathStr}/`),
    );
    if (validSourcePaths.length === 0) return;

    let movedTotalCount = 0;
    const moveFailureList: string[] = [];
    for (const sourcePathStr of validSourcePaths) {
        try {
            const movedTargetPath = await MoveSyncedEntry(sourcePathStr, destFolderPath);
            if (chosenEntryPaths.has(sourcePathStr)) {
                chosenEntryPaths.delete(sourcePathStr);
                chosenEntryPaths.add(movedTargetPath);
            }
            movedTotalCount++;
        } catch (moveErr) {
            moveFailureList.push(`${extractLeafName(sourcePathStr)}: ${moveErr}`);
        }
    }

    lastRenderedSignature = '';
    await reloadWorkspaceFiles();
    if (recentActivityEl) {
        const targetDisplayLabel = destFolderPath || 'Synced Files';
        if (moveFailureList.length > 0 && movedTotalCount === 0) {
            recentActivityEl.textContent = `Could not move: ${moveFailureList.join('; ')}`;
        } else if (movedTotalCount === 1) {
            recentActivityEl.textContent = `Moved ${extractLeafName(validSourcePaths[0])} into ${targetDisplayLabel}.`;
        } else if (movedTotalCount > 1) {
            recentActivityEl.textContent = `Moved ${movedTotalCount} items into ${targetDisplayLabel}.`;
        }
    }
}

/**
 * Render clickable folder breadcrumbs with drag-and-drop move support.
 */
function rebuildBreadcrumbs() {
    const breadcrumbNavEl = document.getElementById('folder-breadcrumbs');
    if (!breadcrumbNavEl) return;
    breadcrumbNavEl.replaceChildren();

    const pathSegments: { label: string; path: string }[] = [{ label: 'Synced Files', path: '' }];
    if (openDirectoryPath) {
        let runningPathStr = '';
        for (const folderSegment of openDirectoryPath.split('/')) {
            runningPathStr = runningPathStr ? `${runningPathStr}/${folderSegment}` : folderSegment;
            pathSegments.push({ label: folderSegment, path: runningPathStr });
        }
    }

    pathSegments.forEach((segmentObj, segmentIdx) => {
        if (segmentIdx > 0) {
            const separatorSpanEl = document.createElement('span');
            separatorSpanEl.className = 'breadcrumb-separator';
            separatorSpanEl.appendChild(createLucideIcon(ChevronRight, { size: 13 }));
            breadcrumbNavEl.appendChild(separatorSpanEl);
        }

        const crumbButtonEl = document.createElement('button');
        crumbButtonEl.type = 'button';
        crumbButtonEl.className = 'breadcrumb-button';
        if (segmentIdx === pathSegments.length - 1) crumbButtonEl.classList.add('is-current');
        crumbButtonEl.textContent = segmentObj.label;
        crumbButtonEl.dataset.folderPath = segmentObj.path;
        crumbButtonEl.addEventListener('click', () => {
            openDirectoryPath = segmentObj.path;
            lastRenderedSignature = '';
            void reloadWorkspaceFiles();
        });
        crumbButtonEl.addEventListener('dragover', (dragEvt) => {
            if (!validateDropTarget(draggingEntryPaths, segmentObj.path)) return;
            dragEvt.preventDefault();
            crumbButtonEl.classList.add('is-drop-target');
        });
        crumbButtonEl.addEventListener('dragleave', () => {
            crumbButtonEl.classList.remove('is-drop-target');
        });
        crumbButtonEl.addEventListener('drop', (dropEvt) => {
            dropEvt.preventDefault();
            crumbButtonEl.classList.remove('is-drop-target');
            const fallbackDragPath = dropEvt.dataTransfer?.getData('text/plain') || '';
            const pathsToRelocate = draggingEntryPaths.length > 0
                ? [...draggingEntryPaths]
                : (fallbackDragPath ? [fallbackDragPath] : []);
            draggingEntryPaths = [];
            if (pathsToRelocate.length > 0) void relocateEntries(pathsToRelocate, segmentObj.path);
        });
        breadcrumbNavEl.appendChild(crumbButtonEl);
    });
}

/**
 * Cap the Synced Files table scroll viewport to six visible rows.
 */
function adjustFileTableHeight() {
    const scrollWrapperEl = document.querySelector<HTMLElement>('.file-table-scroll');
    const tableDomEl = document.querySelector<HTMLTableElement>('.file-table');
    if (!scrollWrapperEl || !tableDomEl) return;
    const bodyRowsList = tableDomEl.tBodies[0]?.rows;
    if (!bodyRowsList?.length) {
        scrollWrapperEl.style.maxHeight = '';
        return;
    }
    const sixthRowEl = bodyRowsList[Math.min(6, bodyRowsList.length) - 1];
    const maxScrollHeightPx = sixthRowEl.getBoundingClientRect().bottom - tableDomEl.getBoundingClientRect().top;
    scrollWrapperEl.style.maxHeight = `${Math.ceil(maxScrollHeightPx)}px`;
}

/**
 * Synchronize row checkboxes, master select-all checkbox, and selection summary.
 */
function syncSelectionDisplay() {
    const summaryLabelEl = document.getElementById('selected-files');
    if (summaryLabelEl) {
        summaryLabelEl.textContent = chosenEntryPaths.size
            ? `${activeSelectionOrigin} (${chosenEntryPaths.size} selected): ${[...chosenEntryPaths].join(', ')}`
            : 'No files selected';
    }

    const rowCheckboxList = Array.from(document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]'));
    for (const rowCheckboxEl of rowCheckboxList) {
        rowCheckboxEl.checked = chosenEntryPaths.has(rowCheckboxEl.value);
        const tableRowEl = rowCheckboxEl.closest('tr');
        tableRowEl?.classList.toggle('selected-file', rowCheckboxEl.checked);
        const nameCellEl = tableRowEl?.querySelector<HTMLElement>('.file-name-cell');
        if (nameCellEl) nameCellEl.draggable = rowCheckboxEl.checked;
    }

    const countBadgeEl = document.getElementById('selected-file-count');
    if (countBadgeEl) {
        countBadgeEl.textContent = `${chosenEntryPaths.size} file${chosenEntryPaths.size === 1 ? '' : 's'} selected`;
    }

    const masterSelectAllEl = document.querySelector<HTMLInputElement>('#select-all-files');
    if (masterSelectAllEl) {
        masterSelectAllEl.checked = rowCheckboxList.length > 0 && rowCheckboxList.every((boxEl) => boxEl.checked);
        masterSelectAllEl.indeterminate = chosenEntryPaths.size > 0 && !masterSelectAllEl.checked;
    }
    syncActionAvailability();
}

/**
 * Check whether an entry timestamp satisfies the active date filter.
 */
function checkDateFilterMatch(isoTimestampStr: string): boolean {
    if (activeDateKey === 'all') return true;
    const entryDateObj = new Date(isoTimestampStr);
    if (Number.isNaN(entryDateObj.getTime())) return false;

    if (activeDateKey === 'custom') {
        const rangeStartDate = dateFromInputEl?.value ? new Date(`${dateFromInputEl.value}T00:00:00`) : null;
        const rangeEndDate = dateToInputEl?.value ? new Date(`${dateToInputEl.value}T23:59:59.999`) : null;
        return (!rangeStartDate || entryDateObj >= rangeStartDate) && (!rangeEndDate || entryDateObj <= rangeEndDate);
    }

    const currentNowDate = new Date();
    const todayStartDate = new Date(currentNowDate.getFullYear(), currentNowDate.getMonth(), currentNowDate.getDate());
    if (activeDateKey === 'today') return entryDateObj >= todayStartDate;

    const lookbackDayCount = activeDateKey === 'week' ? 7 : 30;
    const cutoffDateObj = new Date(todayStartDate);
    cutoffDateObj.setDate(cutoffDateObj.getDate() - lookbackDayCount);
    return entryDateObj >= cutoffDateObj;
}

/**
 * Map a filename extension into a filter category token.
 */
function categorizeExtension(entryFileName: string): string {
    const extLowerStr = entryFileName.includes('.')
        ? entryFileName.slice(entryFileName.lastIndexOf('.')).toLowerCase()
        : '';
    if (['.txt', '.doc', '.docx', '.rtf', '.odt', '.md'].includes(extLowerStr)) return 'document';
    if (['.csv', '.xls', '.xlsx', '.ods'].includes(extLowerStr)) return 'spreadsheet';
    if (extLowerStr === '.pdf') return 'pdf';
    if (['.png', '.jpg', '.jpeg', '.gif', '.webp', '.bmp', '.svg'].includes(extLowerStr)) return 'image';
    if (['.mp4', '.mov', '.avi', '.mkv', '.webm'].includes(extLowerStr)) return 'video';
    return 'other';
}

/**
 * Check whether a file byte size falls inside the active size filter bucket.
 */
function checkSizeFilterMatch(entryByteSize: number): boolean {
    const tenMibBytes = 10 * 1024 * 1024;
    const hundredMibBytes = 100 * 1024 * 1024;
    if (activeSizeKey === 'small') return entryByteSize < tenMibBytes;
    if (activeSizeKey === 'medium') return entryByteSize >= tenMibBytes && entryByteSize <= hundredMibBytes;
    if (activeSizeKey === 'large') return entryByteSize > hundredMibBytes;
    return true;
}

/**
 * Update the Filters button badge count and Clear Filters availability.
 */
function refreshFilterBadge() {
    const activeFilterTotal = [
        activeStatusKey,
        activeTypeKey,
        activeSizeKey,
        activeDateKey !== 'all' ? activeDateKey : '',
    ].filter(Boolean).length;
    if (filterLabelSpanEl) {
        filterLabelSpanEl.textContent = activeFilterTotal ? `Filters (${activeFilterTotal})` : 'Filters';
    }
    const clearFiltersBtn = document.getElementById('clear-filters-button') as HTMLButtonElement | null;
    if (clearFiltersBtn) {
        clearFiltersBtn.disabled = activeFilterTotal === 0;
    }
}

/**
 * Populate the status filter options from core statuses and Go-reported values.
 */
function populateStatusOptions(statusRecordMap: Record<string, string>) {
    if (!statusFilterEl) return;
    const baselineStatuses = ['Local only', 'Modified', 'Synced', 'Conflict'];
    const mergedStatuses = [...new Set([...baselineStatuses, ...Object.values(statusRecordMap).filter(Boolean)])]
        .sort((leftStr, rightStr) => leftStr.localeCompare(rightStr));
    if (activeStatusKey && !mergedStatuses.includes(activeStatusKey)) activeStatusKey = '';
    statusFilterEl.replaceChildren(new Option('All statuses', ''));
    for (const statusLabelStr of mergedStatuses) {
        statusFilterEl.appendChild(new Option(statusLabelStr, statusLabelStr));
    }
    statusFilterEl.value = activeStatusKey;
}

/**
 * Close the open per-entry context menu and reset its trigger ARIA state.
 */
function dismissContextMenu() {
    openContextMenuEl?.remove();
    if (contextMenuOwnerBtn) contextMenuOwnerBtn.setAttribute('aria-expanded', 'false');
    openContextMenuEl = null;
    contextMenuOwnerBtn = null;
}

/**
 * Replace the current selection with a single file targeted by a context action.
 */
function isolateSingleSelection(targetFilePath: string) {
    chosenEntryPaths.clear();
    chosenEntryPaths.add(targetFilePath);
    activeSelectionOrigin = 'File actions';
    syncSelectionDisplay();
}

/**
 * Fetch a single file from the selected peer via Go.
 */
async function fetchSingleEntry(targetFilePath: string) {
    if (!targetPeerAddress || targetPeerId === '__all__') {
        if (recentActivityEl) recentActivityEl.textContent = 'Choose one online device before fetching a file.';
        return;
    }
    markTransferActive(true);
    try {
        const pullOutcome = await PullFileFromPeer(targetPeerAddress, targetFilePath);
        if (recentActivityEl) {
            recentActivityEl.textContent = pullOutcome.keepLocal
                ? `${targetFilePath}: this device already has the newer version.`
                : pullOutcome.conflictFile
                    ? `${targetFilePath}: conflict preserved at ${pullOutcome.conflictFile}.`
                    : `${targetFilePath}: fetched ${pullOutcome.chunksSent}/${pullOutcome.totalChunks} chunks from the selected peer.`;
        }
        await reloadWorkspaceFiles();
    } catch (pullErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Could not fetch ${targetFilePath}: ${describeTransferFailure(pullErr)}`;
    } finally {
        markTransferActive(false);
    }
}

/**
 * Reconstruct and SHA-256 verify a single cached file.
 */
async function verifySingleEntry(targetFilePath: string) {
    markTransferActive(true);
    try {
        await ReconstructStoredFileContents(targetFilePath);
        if (recentActivityEl) {
            recentActivityEl.textContent = `${targetFilePath}: reconstructed and SHA-256 verified in Reconstructed Files.`;
        }
    } catch (verifyErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Could not verify ${targetFilePath}: ${verifyErr}`;
    } finally {
        markTransferActive(false);
    }
}

/**
 * Move a single file into the protected Archive after user confirmation.
 */
async function archiveSingleEntry(targetFilePath: string) {
    const confirmedArchive = await showConfirmDialog({
        title: 'Archive File?',
        message: `Move ${targetFilePath} to Archive? The file will leave Synced Files but remain restorable from Archive.`,
        confirmLabel: 'Archive File',
        variant: 'danger',
    });
    if (!confirmedArchive) return;
    try {
        await ArchiveSyncedFile(targetFilePath);
        chosenEntryPaths.delete(targetFilePath);
        syncSelectionDisplay();
        await reloadWorkspaceFiles();
        if (recentActivityEl) recentActivityEl.textContent = `${targetFilePath}: archived and removed from Synced Files.`;
    } catch (archiveErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Could not archive ${targetFilePath}: ${archiveErr}`;
    }
}

/**
 * Export a synced file or folder ZIP to disk via the native Save dialog.
 */
async function exportWorkspaceEntry(targetEntryPath: string) {
    try {
        const exportedPathStr = await SaveSyncedFileToComputer(targetEntryPath);
        if (recentActivityEl) {
            recentActivityEl.textContent = exportedPathStr
                ? `${targetEntryPath}: saved to ${exportedPathStr}.`
                : `${targetEntryPath}: save canceled.`;
        }
    } catch (exportErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Could not save ${targetEntryPath}: ${exportErr}`;
    }
}

/**
 * Build one button item inside the per-entry context action menu.
 */
function createContextActionBtn(
    actionLabelStr: string,
    isDisabledFlag: boolean,
    disabledHintStr: string,
    clickActionFn: () => void,
) {
    const actionBtnEl = document.createElement('button');
    actionBtnEl.type = 'button';
    actionBtnEl.className = 'file-actions-item';
    actionBtnEl.textContent = actionLabelStr;
    actionBtnEl.disabled = isDisabledFlag;
    actionBtnEl.title = isDisabledFlag ? disabledHintStr : actionLabelStr;
    actionBtnEl.addEventListener('click', () => {
        if (actionBtnEl.disabled) return;
        dismissContextMenu();
        clickActionFn();
    });
    return actionBtnEl;
}

/**
 * Move a workspace folder and its contents into Archive after confirmation.
 */
async function archiveFolderEntry(targetFolderPath: string) {
    const confirmedFolderArchive = await showConfirmDialog({
        title: 'Move Folder to Archive?',
        message: `Move "${targetFolderPath}" and everything inside it to Archive? You can restore the folder from Archive.`,
        confirmLabel: 'Archive Folder',
        variant: 'danger',
    });
    if (!confirmedFolderArchive) return;
    try {
        await DeleteSyncedFolder(targetFolderPath);
        chosenEntryPaths.delete(targetFolderPath);
        for (const selectedPathStr of [...chosenEntryPaths]) {
            if (selectedPathStr.startsWith(`${targetFolderPath}/`)) chosenEntryPaths.delete(selectedPathStr);
        }
        if (openDirectoryPath === targetFolderPath || openDirectoryPath.startsWith(`${targetFolderPath}/`)) {
            openDirectoryPath = resolveParentPath(targetFolderPath);
        }
        lastRenderedSignature = '';
        await reloadWorkspaceFiles();
        if (recentActivityEl) recentActivityEl.textContent = `Moved folder ${targetFolderPath} to Archive.`;
    } catch (folderDeleteErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Could not delete folder ${targetFolderPath}: ${folderDeleteErr}`;
    }
}

/**
 * Prompt for a new filename or folder name and rename it in place via Go.
 */
async function promptRenameEntry(targetEntryPath: string, entryIsFolder: boolean) {
    const existingLeafName = extractLeafName(targetEntryPath);
    const dotPositionIdx = !entryIsFolder ? existingLeafName.lastIndexOf('.') : -1;
    const preservedExtStr = dotPositionIdx > 0 ? existingLeafName.slice(dotPositionIdx) : '';
    const editableStemStr = preservedExtStr ? existingLeafName.slice(0, dotPositionIdx) : existingLeafName;
    const promptBodyStr = preservedExtStr
        ? `Rename file "${existingLeafName}" (keeps ${preservedExtStr}) to:`
        : `Rename ${entryIsFolder ? 'folder' : 'file'} "${existingLeafName}" to:`;

    const enteredNameVal = await showPromptDialog({
        title: entryIsFolder ? 'Rename Folder' : 'Rename File',
        message: promptBodyStr,
        defaultValue: editableStemStr,
        confirmLabel: 'Rename',
    });
    if (enteredNameVal === null) return;

    let sanitizedNewName = enteredNameVal.trim();
    if (!sanitizedNewName) return;
    if (preservedExtStr && !sanitizedNewName.toLowerCase().endsWith(preservedExtStr.toLowerCase())) {
        sanitizedNewName = `${sanitizedNewName}${preservedExtStr}`;
    }
    if (sanitizedNewName === existingLeafName) return;

    try {
        const renamedRelPath = await RenameSyncedEntry(targetEntryPath, sanitizedNewName);
        if (chosenEntryPaths.has(targetEntryPath)) {
            chosenEntryPaths.delete(targetEntryPath);
            chosenEntryPaths.add(renamedRelPath);
        }
        lastRenderedSignature = '';
        await reloadWorkspaceFiles();
        if (recentActivityEl) {
            recentActivityEl.textContent = `Renamed ${existingLeafName} to ${extractLeafName(renamedRelPath)}.`;
        }
    } catch (renameErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Could not rename ${existingLeafName}: ${renameErr}`;
    }
}

/**
 * Open the floating action menu for a file or folder row.
 */
function displayEntryContextMenu(
    triggerBtnEl: HTMLButtonElement | null,
    targetEntryPath: string,
    entryIsFolder = false,
    pointerCoords?: { x: number; y: number },
) {
    if (!pointerCoords && triggerBtnEl && contextMenuOwnerBtn === triggerBtnEl) {
        dismissContextMenu();
        return;
    }
    dismissContextMenu();

    const specificPeerReady = Boolean(targetPeerAddress) && targetPeerId !== '__all__';
    const syncAllowed = !transferBusyFlag && localNodeRegistered && Boolean(targetPeerAddress);
    const fetchAllowed = !transferBusyFlag && localNodeRegistered && specificPeerReady;

    const menuPanelEl = document.createElement('div');
    menuPanelEl.className = 'file-actions-menu';
    menuPanelEl.setAttribute('role', 'menu');
    menuPanelEl.setAttribute('aria-label', `Actions for ${targetEntryPath}`);

    if (entryIsFolder) {
        menuPanelEl.append(
            createContextActionBtn('Open', false, '', () => {
                openDirectoryPath = targetEntryPath;
                lastRenderedSignature = '';
                void reloadWorkspaceFiles();
            }),
            createContextActionBtn('Sync now', !syncAllowed, 'Choose an online destination to sync this folder.', () => {
                isolateSingleSelection(targetEntryPath);
                void dispatchSelectedSync(false);
            }),
            createContextActionBtn('Open Synced Files', !backendGoReady(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFilesFolder().catch((openErr) => {
                    if (recentActivityEl) recentActivityEl.textContent = `Could not open Synced Files: ${openErr}`;
                });
            }),
            createContextActionBtn('Rename', !backendGoReady() || transferBusyFlag, 'Wait for the current transfer to finish.', () => {
                void promptRenameEntry(targetEntryPath, true);
            }),
            createContextActionBtn('Download as ZIP', !backendGoReady(), 'Available when running FileSync.exe or wails dev.', () => {
                void exportWorkspaceEntry(targetEntryPath);
            }),
            createContextActionBtn('Move to archive', transferBusyFlag, 'Wait for the current transfer to finish.', () => {
                void archiveFolderEntry(targetEntryPath);
            }),
        );
    } else {
        menuPanelEl.append(
            createContextActionBtn('Open', !backendGoReady(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFile(targetEntryPath).catch((openErr) => {
                    if (recentActivityEl) recentActivityEl.textContent = `Could not open ${extractLeafName(targetEntryPath)}: ${openErr}`;
                });
            }),
            createContextActionBtn('Sync now', !syncAllowed, 'Choose an online destination to sync this file.', () => {
                isolateSingleSelection(targetEntryPath);
                void dispatchSelectedSync(false);
            }),
            createContextActionBtn('Fetch from peer', !fetchAllowed, 'Choose one specific online device to fetch this file.', () => {
                isolateSingleSelection(targetEntryPath);
                void fetchSingleEntry(targetEntryPath);
            }),
            createContextActionBtn('Rebuild & verify', transferBusyFlag, 'Wait for the current transfer to finish.', () => {
                isolateSingleSelection(targetEntryPath);
                void verifySingleEntry(targetEntryPath);
            }),
            createContextActionBtn('Open Synced Files', !backendGoReady(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFilesFolder().catch((openErr) => {
                    if (recentActivityEl) recentActivityEl.textContent = `Could not open Synced Files: ${openErr}`;
                });
            }),
            createContextActionBtn('Rename', !backendGoReady() || transferBusyFlag, 'Wait for the current transfer to finish.', () => {
                void promptRenameEntry(targetEntryPath, false);
            }),
            createContextActionBtn('Save as…', !backendGoReady(), 'Available when running FileSync.exe or wails dev.', () => {
                void exportWorkspaceEntry(targetEntryPath);
            }),
            createContextActionBtn('Move to archive', transferBusyFlag, 'Wait for the current transfer to finish.', () => {
                void archiveSingleEntry(targetEntryPath);
            }),
        );
    }

    document.body.appendChild(menuPanelEl);
    const btnRect = triggerBtnEl?.getBoundingClientRect();
    const menuRect = menuPanelEl.getBoundingClientRect();
    const rawLeftPx = pointerCoords ? pointerCoords.x : (btnRect ? btnRect.right - menuRect.width : 8);
    const rawTopPx = pointerCoords ? pointerCoords.y : (btnRect ? btnRect.bottom + 6 : 8);
    menuPanelEl.style.left = `${Math.max(8, Math.min(rawLeftPx, window.innerWidth - menuRect.width - 8))}px`;
    menuPanelEl.style.top = `${Math.max(8, Math.min(rawTopPx, window.innerHeight - menuRect.height - 8))}px`;
    triggerBtnEl?.setAttribute('aria-expanded', 'true');
    openContextMenuEl = menuPanelEl;
    contextMenuOwnerBtn = triggerBtnEl;
    menuPanelEl.querySelector<HTMLButtonElement>('.file-actions-item:not(:disabled)')?.focus();
}

/**
 * Load synced entries and statuses from Go and rebuild the workspace table if changed.
 */
async function reloadWorkspaceFiles() {
    if (!backendGoReady() || fileScanBusy) return;
    fileScanBusy = true;
    const listStatusEl = document.getElementById('file-list-status');

    try {
        const [fetchedEntries, fetchedStatuses] = await Promise.all([
            ListSyncedFiles(),
            GetFileSyncStatuses().catch(() => ({} as Record<string, string>)),
        ]);
        cachedFileEntries = fetchedEntries;
        if (openDirectoryPath && !fetchedEntries.some((entryObj) => entryObj.isDir && entryObj.name === openDirectoryPath)) {
            openDirectoryPath = '';
        }
        rebuildBreadcrumbs();

        for (const selectedPathStr of chosenEntryPaths) {
            if (!fetchedEntries.some((entryObj) => entryObj.name === selectedPathStr)) {
                chosenEntryPaths.delete(selectedPathStr);
            }
        }
        syncSelectionDisplay();
        populateStatusOptions(fetchedStatuses);

        const filtersApplied = Boolean(
            activeSearchText || activeStatusKey || activeDateKey !== 'all' || activeTypeKey || activeSizeKey,
        );
        const visibleEntries = fetchedEntries.filter((entryObj) => {
            if (!filtersApplied && resolveParentPath(entryObj.name) !== openDirectoryPath) return false;
            const statusTextVal = fetchedStatuses[entryObj.name] || 'Local only';
            const categoryToken = entryObj.isDir ? 'folder' : categorizeExtension(entryObj.name);
            return entryObj.name.toLocaleLowerCase().includes(activeSearchText)
                && (!activeStatusKey || statusTextVal === activeStatusKey)
                && checkDateFilterMatch(entryObj.modified)
                && (!activeTypeKey || categoryToken === activeTypeKey)
                && checkSizeFilterMatch(entryObj.size);
        });

        const nextTableSignature = JSON.stringify({
            syncedFiles: fetchedEntries,
            fileStatuses: fetchedStatuses,
            currentFolderPath: openDirectoryPath,
            currentChunkSizeBytes: activeChunkBytes,
            fileSearchTerm: activeSearchText,
            fileStatusFilter: activeStatusKey,
            fileDateFilter: activeDateKey,
            fileTypeFilter: activeTypeKey,
            fileSizeFilter: activeSizeKey,
            customDateStart: dateFromInputEl?.value,
            customDateEnd: dateToInputEl?.value,
        });

        if (nextTableSignature !== lastRenderedSignature) {
            const tableBodyEl = document.getElementById('synced-file-list');
            if (!tableBodyEl) return;
            dismissContextMenu();
            tableBodyEl.replaceChildren();

            for (const entryItem of visibleEntries) {
                const entryIsFolder = Boolean(entryItem.isDir);
                const tableRowEl = document.createElement('tr');
                tableRowEl.dataset.entryName = entryItem.name;
                if (entryIsFolder) {
                    tableRowEl.classList.add('is-folder-row');
                    tableRowEl.dataset.folderPath = entryItem.name;
                    tableRowEl.addEventListener('dragover', (dragEvt) => {
                        if (!validateDropTarget(draggingEntryPaths, entryItem.name)) return;
                        dragEvt.preventDefault();
                        tableRowEl.classList.add('is-drop-target');
                    });
                    tableRowEl.addEventListener('dragleave', () => {
                        tableRowEl.classList.remove('is-drop-target');
                    });
                    tableRowEl.addEventListener('drop', (dropEvt) => {
                        dropEvt.preventDefault();
                        tableRowEl.classList.remove('is-drop-target');
                        const fallbackPath = dropEvt.dataTransfer?.getData('text/plain') || '';
                        const pathsToMove = draggingEntryPaths.length > 0
                            ? [...draggingEntryPaths]
                            : (fallbackPath ? [fallbackPath] : []);
                        draggingEntryPaths = [];
                        if (pathsToMove.length > 0) void relocateEntries(pathsToMove, entryItem.name);
                    });
                }

                const checkCellEl = document.createElement('td');
                const nameCellEl = document.createElement('td');
                nameCellEl.draggable = chosenEntryPaths.has(entryItem.name);
                nameCellEl.className = 'file-name-cell';
                nameCellEl.addEventListener('dragstart', (dragStartEvt) => {
                    stopDragSelection();
                    draggingEntryPaths = chosenEntryPaths.has(entryItem.name) && chosenEntryPaths.size > 1
                        ? [...chosenEntryPaths]
                        : [entryItem.name];
                    dragStartEvt.dataTransfer?.setData('text/plain', entryItem.name);
                    if (dragStartEvt.dataTransfer) dragStartEvt.dataTransfer.effectAllowed = 'move';
                    document.querySelectorAll<HTMLTableRowElement>('#synced-file-list tr').forEach((candidateRowEl) => {
                        const boxInputEl = candidateRowEl.querySelector<HTMLInputElement>('input[type="checkbox"]');
                        if (boxInputEl && draggingEntryPaths.includes(boxInputEl.value)) {
                            candidateRowEl.classList.add('is-dragging');
                        }
                    });
                });
                nameCellEl.addEventListener('dragend', () => {
                    draggingEntryPaths = [];
                    document.querySelectorAll('#synced-file-list tr.is-dragging').forEach((dragRowEl) => {
                        dragRowEl.classList.remove('is-dragging');
                    });
                });

                const rowCheckInput = document.createElement('input');
                rowCheckInput.type = 'checkbox';
                rowCheckInput.name = 'sync-file';
                rowCheckInput.value = entryItem.name;
                rowCheckInput.checked = chosenEntryPaths.has(entryItem.name);
                tableRowEl.classList.toggle('selected-file', rowCheckInput.checked);

                const toggleRowChecked = (checkedVal: boolean) => {
                    if (checkedVal) chosenEntryPaths.add(entryItem.name);
                    else chosenEntryPaths.delete(entryItem.name);
                    activeSelectionOrigin = 'Synced Files';
                    syncSelectionDisplay();
                };

                tableRowEl.addEventListener('mousedown', (mouseDownEvt) => {
                    if (mouseDownEvt.button !== 0) return;
                    const clickedTargetEl = mouseDownEvt.target as HTMLElement | null;
                    if (clickedTargetEl === rowCheckInput || clickedTargetEl?.closest('.file-actions-trigger')) return;
                    if (clickedTargetEl?.closest('.file-name-cell') && chosenEntryPaths.has(entryItem.name)) return;
                    mouseDownEvt.preventDefault();
                    skipNextRowClick = false;
                    dragSelectActive = true;
                    dragSelectCheck = !chosenEntryPaths.has(entryItem.name);
                    dragAnchorPath = entryItem.name;
                    dragMovedRows = false;
                    document.getElementById('synced-file-list')?.classList.add('is-left-selecting');
                });
                rowCheckInput.addEventListener('change', () => { toggleRowChecked(rowCheckInput.checked); });
                checkCellEl.addEventListener('click', (clickEvt) => {
                    if (clickEvt.target === rowCheckInput) return;
                    if (skipNextRowClick) {
                        skipNextRowClick = false;
                        return;
                    }
                    toggleRowChecked(!chosenEntryPaths.has(entryItem.name));
                });

                const entryLabelText = filtersApplied ? entryItem.name : extractLeafName(entryItem.name);
                if (entryIsFolder) {
                    const folderNameBtn = document.createElement('button');
                    folderNameBtn.type = 'button';
                    folderNameBtn.className = 'folder-name-button';
                    folderNameBtn.title = 'Click to select, double-click to open';
                    folderNameBtn.append(createLucideIcon(Folder, { size: 15 }), document.createTextNode(entryLabelText));
                    folderNameBtn.addEventListener('click', () => {
                        if (skipNextRowClick) {
                            skipNextRowClick = false;
                            return;
                        }
                        toggleRowChecked(!chosenEntryPaths.has(entryItem.name));
                    });
                    tableRowEl.addEventListener('dblclick', (dblClickEvt) => {
                        if (dblClickEvt.target === rowCheckInput) return;
                        openDirectoryPath = entryItem.name;
                        lastRenderedSignature = '';
                        void reloadWorkspaceFiles();
                    });
                    nameCellEl.appendChild(folderNameBtn);
                } else {
                    nameCellEl.textContent = entryLabelText;
                    nameCellEl.title = 'Click to select, double-click to open';
                    nameCellEl.addEventListener('click', () => {
                        if (skipNextRowClick) {
                            skipNextRowClick = false;
                            return;
                        }
                        toggleRowChecked(!chosenEntryPaths.has(entryItem.name));
                    });
                    nameCellEl.addEventListener('dblclick', () => {
                        void OpenSyncedFile(entryItem.name).catch((openErr) => {
                            if (recentActivityEl) recentActivityEl.textContent = `Could not open ${entryItem.name}: ${openErr}`;
                        });
                    });
                }

                checkCellEl.appendChild(rowCheckInput);
                tableRowEl.append(checkCellEl, nameCellEl);

                const statusTextVal = fetchedStatuses[entryItem.name] || 'Local only';
                const formattedSizeStr = formatTableBytes(entryItem.size);
                const formattedChunkStr = entryIsFolder ? '—' : formatBlockLabel(entryItem.lastSyncChunkSize);
                const columnValues = [
                    statusTextVal,
                    formattedSizeStr,
                    formatEntryTimestamp(entryItem.modified),
                    formattedChunkStr,
                ];
                for (const [colIdx, cellTextStr] of columnValues.entries()) {
                    const cellTdEl = document.createElement('td');
                    if (colIdx === 0) {
                        const statusPillEl = document.createElement('span');
                        statusPillEl.className = `status-pill file-status-${statusTextVal.toLowerCase().replace(/\s+/g, '-')}`;
                        statusPillEl.textContent = cellTextStr;
                        cellTdEl.appendChild(statusPillEl);
                    } else {
                        cellTdEl.textContent = cellTextStr;
                    }
                    tableRowEl.appendChild(cellTdEl);
                }

                tableRowEl.addEventListener('contextmenu', (ctxMenuEvt) => {
                    ctxMenuEvt.preventDefault();
                    ctxMenuEvt.stopPropagation();
                    if (!chosenEntryPaths.has(entryItem.name)) {
                        isolateSingleSelection(entryItem.name);
                    }
                    displayEntryContextMenu(null, entryItem.name, entryIsFolder, {
                        x: ctxMenuEvt.clientX,
                        y: ctxMenuEvt.clientY,
                    });
                });
                tableBodyEl.appendChild(tableRowEl);
            }

            if (visibleEntries.length === 0 && (fetchedEntries.length > 0 || openDirectoryPath !== '')) {
                const emptyFilterRow = document.createElement('tr');
                const emptyFilterCell = document.createElement('td');
                emptyFilterCell.colSpan = 7;
                emptyFilterCell.className = 'file-filter-empty';
                emptyFilterCell.textContent = filtersApplied
                    ? 'No files match the current search and filter.'
                    : 'This folder is empty. Drag files here or add files/folders.';
                emptyFilterRow.appendChild(emptyFilterCell);
                tableBodyEl.appendChild(emptyFilterRow);
            }

            adjustFileTableHeight();
            lastRenderedSignature = nextTableSignature;
        }

        const scrollWrapperEl = document.getElementById('file-table-scroll');
        const emptyBoxEl = document.getElementById('file-empty-state');
        const showRootEmpty = fetchedEntries.length === 0 && openDirectoryPath === '';
        if (scrollWrapperEl) scrollWrapperEl.hidden = showRootEmpty;
        if (emptyBoxEl) emptyBoxEl.hidden = !showRootEmpty;
        if (listStatusEl) {
            listStatusEl.textContent = filtersApplied && fetchedEntries.length
                ? `${visibleEntries.length} of ${fetchedEntries.length} item(s) shown`
                : visibleEntries.length
                    ? `${visibleEntries.length} item(s) in ${openDirectoryPath || 'Synced Files'}`
                    : '0 items in Synced Files';
        }
    } catch (listErr) {
        if (listStatusEl) listStatusEl.textContent = `Cannot load Synced Files: ${listErr}`;
    } finally {
        fileScanBusy = false;
    }
}

/**
 * Sync all custom filter dropdown widgets with their underlying native selects.
 */
function syncFilterDropdowns() {
    for (const redrawFn of filterRefreshCallbacks) redrawFn();
}

/**
 * Collapse all open custom filter dropdowns except an optional active wrapper.
 */
function collapseFilterDropdowns(activeWrapperEl?: HTMLElement) {
    document.querySelectorAll<HTMLElement>('.filter-dropdown.is-open').forEach((dropdownEl) => {
        if (dropdownEl !== activeWrapperEl) dropdownEl.classList.remove('is-open');
    });
}

/**
 * Replace a native filter select with a dark, scrollable custom dropdown widget.
 */
function attachCustomDropdown(nativeSelectEl: HTMLSelectElement | null) {
    if (!nativeSelectEl || !nativeSelectEl.parentElement) return;

    const dropdownWrapperEl = document.createElement('div');
    dropdownWrapperEl.className = 'filter-dropdown';
    const triggerBtnEl = document.createElement('button');
    triggerBtnEl.type = 'button';
    triggerBtnEl.className = 'filter-dropdown-trigger';
    triggerBtnEl.setAttribute('aria-haspopup', 'listbox');
    triggerBtnEl.setAttribute('aria-expanded', 'false');

    const triggerLabelEl = document.createElement('span');
    triggerLabelEl.className = 'filter-dropdown-label';
    triggerBtnEl.append(triggerLabelEl, createLucideIcon(ChevronDown, { size: 14 }));

    const optionsMenuEl = document.createElement('div');
    optionsMenuEl.className = 'filter-dropdown-menu';
    optionsMenuEl.setAttribute('role', 'listbox');

    const rebuildOptionItems = () => {
        const chosenOption = nativeSelectEl.selectedOptions[0] ?? nativeSelectEl.options[0];
        triggerLabelEl.textContent = chosenOption?.textContent ?? '';
        optionsMenuEl.replaceChildren();
        for (const optionNode of Array.from(nativeSelectEl.options)) {
            const optionBtnEl = document.createElement('button');
            optionBtnEl.type = 'button';
            optionBtnEl.className = 'filter-dropdown-option';
            optionBtnEl.setAttribute('role', 'option');
            const isActiveOpt = optionNode.value === nativeSelectEl.value;
            optionBtnEl.classList.toggle('is-selected', isActiveOpt);
            optionBtnEl.setAttribute('aria-selected', String(isActiveOpt));
            optionBtnEl.textContent = optionNode.textContent ?? '';
            optionBtnEl.addEventListener('click', (clickEvt) => {
                clickEvt.preventDefault();
                clickEvt.stopPropagation();
                nativeSelectEl.value = optionNode.value;
                dropdownWrapperEl.classList.remove('is-open');
                triggerBtnEl.setAttribute('aria-expanded', 'false');
                nativeSelectEl.dispatchEvent(new Event('change', { bubbles: true }));
                rebuildOptionItems();
            });
            optionsMenuEl.appendChild(optionBtnEl);
        }
    };

    triggerBtnEl.addEventListener('click', (clickEvt) => {
        clickEvt.preventDefault();
        clickEvt.stopPropagation();
        const shouldOpen = !dropdownWrapperEl.classList.contains('is-open');
        collapseFilterDropdowns(dropdownWrapperEl);
        dropdownWrapperEl.classList.toggle('is-open', shouldOpen);
        triggerBtnEl.setAttribute('aria-expanded', String(shouldOpen));
        if (shouldOpen) rebuildOptionItems();
    });

    nativeSelectEl.classList.add('filter-native-select');
    nativeSelectEl.tabIndex = -1;
    nativeSelectEl.setAttribute('aria-hidden', 'true');
    nativeSelectEl.parentElement.insertBefore(dropdownWrapperEl, nativeSelectEl);
    dropdownWrapperEl.append(triggerBtnEl, optionsMenuEl, nativeSelectEl);

    const optionsObserver = new MutationObserver(rebuildOptionItems);
    optionsObserver.observe(nativeSelectEl, { childList: true });
    nativeSelectEl.addEventListener('change', rebuildOptionItems);
    filterRefreshCallbacks.push(rebuildOptionItems);
    rebuildOptionItems();
}

/**
 * Open the native Go file picker and select imported files in the workspace.
 */
async function promptImportFiles(triggerBtnEl = addFilesTriggerBtn) {
    if (!triggerBtnEl) return;
    const captionSpanEl = triggerBtnEl.querySelector('span:last-child');
    const savedCaptionStr = captionSpanEl?.textContent ?? 'Add Files';
    triggerBtnEl.disabled = true;
    if (captionSpanEl) captionSpanEl.textContent = 'Adding...';

    try {
        const importOutcome = await ImportSelectedWorkspaceFiles();
        await reloadWorkspaceFiles();
        if (importOutcome.names.length) {
            chosenEntryPaths.clear();
            importOutcome.names.forEach((entryName) => chosenEntryPaths.add(entryName));
            activeSelectionOrigin = 'File picker — Synced Files';
            syncSelectionDisplay();
        }
        if (importOutcome.errors.length && recentActivityEl) {
            recentActivityEl.textContent = importOutcome.errors.join('\n');
        }
    } catch (importErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Cannot add file: ${importErr}`;
    } finally {
        triggerBtnEl.disabled = false;
        if (captionSpanEl) captionSpanEl.textContent = savedCaptionStr;
    }
}

/**
 * Import OS-dropped files or folders into the target workspace folder.
 */
async function importDroppedEntries(sourceOsPaths: string[], destFolderPath = openDirectoryPath) {
    if (sourceOsPaths.length === 0) return;
    try {
        const dropOutcome = await AddDroppedFilesToFolder(sourceOsPaths, destFolderPath);
        await reloadWorkspaceFiles();
        if (dropOutcome.names.length) {
            chosenEntryPaths.clear();
            for (const entryName of dropOutcome.names) chosenEntryPaths.add(entryName);
            activeSelectionOrigin = 'Dropped items — Synced Files';
            syncSelectionDisplay();
            if (recentActivityEl) {
                const pluralSuffix = dropOutcome.names.length === 1 ? '' : 's';
                recentActivityEl.textContent = `${dropOutcome.names.length} item${pluralSuffix} added to ${destFolderPath || 'Synced Files'}.`;
            }
        }
        if (dropOutcome.errors.length && recentActivityEl) {
            recentActivityEl.textContent = dropOutcome.errors.join('\n');
        }
    } catch (dropErr) {
        if (recentActivityEl) {
            recentActivityEl.textContent = `Cannot add dropped item: ${describeTransferFailure(dropErr)}`;
        }
    }
}

// --- Event Wiring & Initialization ---

positionActivityCard();
compactMediaQuery.addEventListener('change', positionActivityCard);

const persistedSidebarPx = Number(window.localStorage.getItem('filesync-sidebar-width'));
if (Number.isFinite(persistedSidebarPx)) applySidebarWidth(persistedSidebarPx);

splitterHandleEl?.addEventListener('pointerdown', (pointerDownEvt) => {
    if (window.matchMedia('(max-width: 720px)').matches) return;
    splitterHandleEl.setPointerCapture(pointerDownEvt.pointerId);
    document.body.classList.add('is-resizing-sidebar');
    const handlePointerDrag = (moveEvt: PointerEvent) => applySidebarWidth(moveEvt.clientX);
    const releasePointerDrag = () => {
        document.body.classList.remove('is-resizing-sidebar');
        splitterHandleEl.removeEventListener('pointermove', handlePointerDrag);
        splitterHandleEl.removeEventListener('pointerup', releasePointerDrag);
        splitterHandleEl.removeEventListener('pointercancel', releasePointerDrag);
    };
    splitterHandleEl.addEventListener('pointermove', handlePointerDrag);
    splitterHandleEl.addEventListener('pointerup', releasePointerDrag);
    splitterHandleEl.addEventListener('pointercancel', releasePointerDrag);
});

splitterHandleEl?.addEventListener('keydown', (keyDownEvt: KeyboardEvent) => {
    if (keyDownEvt.key !== 'ArrowLeft' && keyDownEvt.key !== 'ArrowRight') return;
    keyDownEvt.preventDefault();
    const currentWidthPx = Number.parseInt(getComputedStyle(document.documentElement).getPropertyValue('--sidebar-width'), 10) || 220;
    applySidebarWidth(currentWidthPx + (keyDownEvt.key === 'ArrowRight' ? 12 : -12));
});

document.getElementById('sync-dashboard-tab')?.addEventListener('click', () => activatePrimaryTab('sync'));
document.getElementById('connections-tab')?.addEventListener('click', () => activatePrimaryTab('connections'));
document.getElementById('open-connections-button')?.addEventListener('click', () => activatePrimaryTab('connections'));
nodeSummaryCard?.addEventListener('click', focusRoleSelector);
nodeSummaryCard?.addEventListener('keydown', (keyDownEvt: KeyboardEvent) => {
    if (keyDownEvt.key !== 'Enter' && keyDownEvt.key !== ' ') return;
    keyDownEvt.preventDefault();
    focusRoleSelector();
});

document.getElementById('find-coordinator-button')?.addEventListener('click', () => { void scanLanCoordinators(); });
document.getElementById('peer-picker-popover')?.addEventListener('toggle', (toggleEvt) => {
    const pickerButtonEl = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    pickerButtonEl?.setAttribute('aria-expanded', String((toggleEvt as ToggleEvent).newState === 'open'));
});

window.addEventListener('beforeunload', () => peerListObserver.disconnect());
if (fileTableElement) fileTableObserver.observe(fileTableElement);
window.addEventListener('beforeunload', () => fileTableObserver.disconnect());

roleDropdownEl?.addEventListener('change', () => {
    const selectedVal = roleDropdownEl.value;
    if (localRunsCoord && selectedVal !== 'coordinator') {
        roleDropdownEl.value = 'coordinator';
        return;
    }
    if (!selectedVal) {
        roleFormDirty = false;
        syncRoleControls(false);
        void pollRegistrationState();
        return;
    }
    const wantsCoord = selectedVal === 'coordinator';
    if (wantsCoord && !localRunsCoord && (localNodeRegistered || currentRegState === 'registered')) {
        roleDropdownEl.value = 'client';
        return;
    }
    roleFormDirty = true;
    if (!wantsCoord && coordAddrInputEl) coordAddrInputEl.value = '';
    syncRoleControls(wantsCoord);
    if (!wantsCoord) void enterClientMode();
});

coordAddrInputEl?.addEventListener('input', () => {
    roleFormDirty = true;
    previewPendingRole(false);
});
pairCodeInputEl?.addEventListener('input', () => {
    pairCodeInputEl.value = pairCodeInputEl.value.replace(/\D/g, '').slice(0, 6);
    roleFormDirty = true;
});
pairCodeInputEl?.addEventListener('keydown', (keyDownEvt) => {
    if (keyDownEvt.key === 'Enter' && applyRoleActionBtn && !applyRoleActionBtn.disabled && !applyRoleActionBtn.hidden) {
        keyDownEvt.preventDefault();
        applyRoleActionBtn.click();
    }
});

document.getElementById('toggle-manual-coordinator-button')?.addEventListener('click', () => {
    showingCoordSearch = false;
    coordScanActive = false;
    const searchResultEl = document.getElementById('coordinator-search-results');
    if (searchResultEl) searchResultEl.replaceChildren();
    const findCoordBtn = document.querySelector<HTMLButtonElement>('#find-coordinator-button');
    if (findCoordBtn) findCoordBtn.disabled = false;
    manualFieldsVisible = true;
    syncRoleControls(false);
    coordAddrInputEl?.focus();
});

document.getElementById('change-coordinator-button')?.addEventListener('click', () => {
    manualFieldsVisible = false;
    if (coordAddrInputEl) coordAddrInputEl.value = '';
    if (pairCodeInputEl) pairCodeInputEl.value = '';
    roleFormDirty = false;
    syncRoleControls(false);
});

document.getElementById('disconnect-coordinator-button')?.addEventListener('click', async () => {
    const disconnectBtn = document.querySelector<HTMLButtonElement>('#disconnect-coordinator-button');
    if (disconnectBtn) disconnectBtn.disabled = true;
    try {
        await DisconnectFromCoordinator();
        roleFormDirty = false;
        await pollRegistrationState();
    } catch (disconnectErr) {
        displayTechnicalError(disconnectErr);
    } finally {
        if (disconnectBtn) {
            disconnectBtn.disabled = currentRegState === 'registering' || currentRegState === 'reconnecting';
        }
    }
});

document.getElementById('reconnect-coordinator-button')?.addEventListener('click', async () => {
    const reconnectBtn = document.querySelector<HTMLButtonElement>('#reconnect-coordinator-button');
    if (reconnectBtn) reconnectBtn.disabled = true;
    try {
        await ReconnectToCoordinator();
        roleFormDirty = false;
        await pollRegistrationState();
    } catch (reconnectErr) {
        displayTechnicalError(reconnectErr);
    } finally {
        if (reconnectBtn) reconnectBtn.disabled = false;
    }
});

document.getElementById('connected-change-coordinator-button')?.addEventListener('click', async () => {
    const confirmedSwitch = await showConfirmDialog({
        title: 'Switch Coordinator?',
        message: 'Clear your current coordinator pairing so you can choose a new one?',
        confirmLabel: 'Switch',
        variant: 'danger',
    });
    if (!confirmedSwitch) return;
    const switchBtn = document.querySelector<HTMLButtonElement>('#connected-change-coordinator-button');
    if (switchBtn) switchBtn.disabled = true;
    try {
        await ForgetCoordinatorRegistration();
        manualFieldsVisible = false;
        roleFormDirty = false;
        if (coordAddrInputEl) coordAddrInputEl.value = '';
        if (pairCodeInputEl) pairCodeInputEl.value = '';
        await pollRegistrationState();
    } catch (switchErr) {
        displayTechnicalError(switchErr);
    } finally {
        if (switchBtn) switchBtn.disabled = currentRegState === 'registering' || currentRegState === 'reconnecting';
    }
});

document.getElementById('forget-registration-button')?.addEventListener('click', async () => {
    const confirmedForget = await showConfirmDialog({
        title: 'Forget Registration Data?',
        message: 'Delete saved coordinator registration and certificates? You will need a new pairing code to reconnect.',
        confirmLabel: 'Forget',
        variant: 'danger',
    });
    if (!confirmedForget) return;
    const forgetBtn = document.querySelector<HTMLButtonElement>('#forget-registration-button');
    if (forgetBtn) forgetBtn.disabled = true;
    try {
        await ForgetCoordinatorRegistration();
        manualFieldsVisible = false;
        roleFormDirty = false;
        if (coordAddrInputEl) coordAddrInputEl.value = '';
        if (pairCodeInputEl) pairCodeInputEl.value = '';
        await pollRegistrationState();
    } catch (forgetErr) {
        displayTechnicalError(forgetErr);
    } finally {
        if (forgetBtn) forgetBtn.disabled = currentRegState === 'registering' || currentRegState === 'reconnecting';
    }
});

document.getElementById('stop-pairing-button')?.addEventListener('click', async () => {
    const stopPairBtn = document.querySelector<HTMLButtonElement>('#stop-pairing-button');
    if (stopPairBtn) stopPairBtn.disabled = true;
    try {
        await StopCoordinatorPairing();
        await syncPairingWindow();
    } catch (stopErr) {
        displayTechnicalError(stopErr);
    } finally {
        if (stopPairBtn) stopPairBtn.disabled = false;
    }
});

document.getElementById('stop-coordinator-button')?.addEventListener('click', async () => {
    const confirmedStop = await showConfirmDialog({
        title: 'End Coordinator Session?',
        message: 'Connected clients will go offline until you start the coordinator again.',
        confirmLabel: 'End Session',
        variant: 'danger',
    });
    if (!confirmedStop) return;
    const stopCoordBtn = document.querySelector<HTMLButtonElement>('#stop-coordinator-button');
    if (stopCoordBtn) stopCoordBtn.disabled = true;
    try {
        await StopCoordinatorRegistry();
        roleFormDirty = false;
        if (roleDropdownEl) roleDropdownEl.value = 'coordinator';
        await pollRegistrationState();
    } catch (stopErr) {
        displayTechnicalError(stopErr);
    } finally {
        if (stopCoordBtn) stopCoordBtn.disabled = false;
    }
});

document.getElementById('copy-coordinator-address-button')?.addEventListener('click', async (clickEvt) => {
    const buttonNode = clickEvt.currentTarget as HTMLButtonElement | null;
    if (!localBindAddress || !navigator.clipboard) return;
    try {
        await navigator.clipboard.writeText(localBindAddress);
        if (buttonNode) {
            const origText = buttonNode.textContent;
            buttonNode.textContent = 'Copied!';
            window.setTimeout(() => { buttonNode.textContent = origText; }, 1400);
        }
    } catch {
        // Ignore clipboard errors in restricted contexts.
    }
});

document.getElementById('coordinator-custom-name')?.addEventListener('input', (inputEvt) => {
    (inputEvt.currentTarget as HTMLInputElement).dataset.userEdited = '1';
});
document.getElementById('coordinator-discoverable')?.addEventListener('change', (changeEvt) => {
    (changeEvt.currentTarget as HTMLInputElement).dataset.userEdited = '1';
});

applyRoleActionBtn?.addEventListener('click', async () => {
    applyRoleActionBtn.disabled = true;
    try {
        const wantsCoord = selectedRoleIsCoord();
        if (wantsCoord) {
            const customNameEl = document.querySelector<HTMLInputElement>('#coordinator-custom-name');
            const discoverableEl = document.querySelector<HTMLInputElement>('#coordinator-discoverable');
            await SetCoordinatorOptions(customNameEl?.value ?? '', discoverableEl?.checked ?? true, 2);
            if (customNameEl) delete customNameEl.dataset.userEdited;
            if (discoverableEl) delete discoverableEl.dataset.userEdited;
        }
        await ConfigureCoordinatorConnection(wantsCoord, coordAddrInputEl?.value ?? '', pairCodeInputEl?.value ?? '');
        if (wantsCoord && document.querySelector<HTMLInputElement>('#coordinator-auto-pair')?.checked) {
            await StartCoordinatorPairing().catch(() => undefined);
        }
        roleFormDirty = false;
        showingCoordSearch = false;
        const searchResultEl = document.getElementById('coordinator-search-results');
        if (searchResultEl) searchResultEl.replaceChildren();
        await pollRegistrationState();
    } catch (configErr) {
        const regSummaryEl = document.getElementById('registration-status');
        if (regSummaryEl) regSummaryEl.textContent = describeConnectionFailure(configErr);
        displayTechnicalError(configErr);
    } finally {
        applyRoleActionBtn.disabled = false;
        updateLockoutNotice();
    }
});

openPairWindowBtn?.addEventListener('click', async () => {
    const origBtnText = openPairWindowBtn.textContent;
    openPairWindowBtn.disabled = true;
    openPairWindowBtn.textContent = 'Creating code...';
    try {
        await StartCoordinatorPairing();
        await syncPairingWindow();
    } catch (pairErr) {
        const codeHeadingEl = document.getElementById('pairing-code-display');
        const countdownSpanEl = document.getElementById('pairing-countdown');
        if (codeHeadingEl) codeHeadingEl.textContent = 'Cannot create code';
        if (countdownSpanEl) countdownSpanEl.textContent = describeConnectionFailure(pairErr);
    } finally {
        openPairWindowBtn.disabled = false;
        openPairWindowBtn.textContent = origBtnText;
    }
});

document.getElementById('registered-devices-button')?.addEventListener('click', async () => {
    const refreshBtnEl = document.querySelector<HTMLButtonElement>('#registered-devices-button');
    const refreshSpanEl = refreshBtnEl?.querySelector<HTMLElement>('.refresh-label');
    const statusLabelEl = document.getElementById('registered-devices-status');
    if (refreshBtnEl) {
        refreshBtnEl.disabled = true;
        refreshBtnEl.classList.add('is-refreshing');
    }
    if (refreshSpanEl) refreshSpanEl.textContent = 'Refreshing...';
    if (statusLabelEl) statusLabelEl.textContent = '· Checking coordinator...';
    peerListContainerEl?.classList.add('is-refreshing');

    showingCoordSearch = false;
    const searchResultEl = document.getElementById('coordinator-search-results');
    if (searchResultEl) searchResultEl.replaceChildren();

    const refreshOriginMs = Date.now();
    try {
        if (backendGoReady()) {
            const regStatusPayload = await GetRegistrationStatus();
            const regSummaryEl = document.getElementById('registration-status');
            if (regSummaryEl) drawRegistrationSummary(regSummaryEl, regStatusPayload);
            if (!regStatusPayload.configured || !regStatusPayload.registered) {
                populatePeerDirectory([]);
            } else {
                const remotePeerList = await GetRegisteredDevices();
                populatePeerDirectory(remotePeerList);
            }
        }
        const elapsedMs = Date.now() - refreshOriginMs;
        if (elapsedMs < 350) {
            await new Promise((resolveFn) => window.setTimeout(resolveFn, 350 - elapsedMs));
        }
        if (statusLabelEl) {
            statusLabelEl.textContent = `· Updated ${new Date().toLocaleTimeString([], { hour: 'numeric', minute: '2-digit', second: '2-digit' })}`;
        }
    } catch (refreshErr) {
        if (statusLabelEl) statusLabelEl.textContent = `· Refresh failed: ${describeConnectionFailure(refreshErr)}`;
    } finally {
        peerListContainerEl?.classList.remove('is-refreshing');
        if (refreshBtnEl) {
            refreshBtnEl.disabled = false;
            refreshBtnEl.classList.remove('is-refreshing');
        }
        if (refreshSpanEl) refreshSpanEl.textContent = 'Refresh';
    }
});

autoSyncToggleEl?.addEventListener('change', () => { void saveAutoSyncSetting(); });
chunkPresetBtns.forEach((pillBtnEl) => {
    pillBtnEl.addEventListener('click', () => { void updateChunkSetting(Number(pillBtnEl.dataset.chunkSize)); });
});
void syncSettingsReadout();
window.addEventListener('filesync-settings-changed', () => { void syncSettingsReadout(); });

document.addEventListener('pointerdown', (pointerEvt) => {
    if (diagnosticsMenuEl?.open && pointerEvt.target instanceof Node && !diagnosticsMenuEl.contains(pointerEvt.target)) {
        diagnosticsMenuEl.open = false;
    }
}, { capture: true });
diagnosticsMenuEl?.addEventListener('keydown', (keyDownEvt) => {
    if (keyDownEvt.key === 'Escape' && diagnosticsMenuEl.open) {
        diagnosticsMenuEl.open = false;
        diagnosticsMenuEl.querySelector('summary')?.focus();
    }
});

pauseTransferBtn?.addEventListener('click', async () => {
    const activeJobRef = runningTransferJob;
    if (!activeJobRef || activeJobRef.cancellation) return;
    const nextPausedVal = !transferPausedFlag;
    pauseTransferBtn.disabled = true;
    try {
        await SetTransferPaused(nextPausedVal);
        if (runningTransferJob !== activeJobRef || activeJobRef.cancellation) return;
        transferPausedFlag = nextPausedVal;
        pauseTransferBtn.textContent = transferPausedFlag ? 'Resume' : 'Pause';
        if (activeCardDetailEl) {
            activeCardDetailEl.textContent = transferPausedFlag ? 'Transfer paused. Resume when ready.' : 'Transfer resumed.';
        }
        if (recentActivityEl) {
            recentActivityEl.textContent = `${activeJobRef.fileName}: transfer ${transferPausedFlag ? 'paused' : 'resumed'}.`;
        }
    } catch (pauseErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Cannot change transfer state: ${describeTransferFailure(pauseErr)}`;
    } finally {
        if (runningTransferJob === activeJobRef) pauseTransferBtn.disabled = Boolean(activeJobRef.cancellation);
    }
});

cancelTransferBtn?.addEventListener('click', async () => {
    const activeJobRef = runningTransferJob;
    if (!activeJobRef || activeJobRef.cancellation) return;
    cancelTransferBtn.disabled = true;
    if (pauseTransferBtn) pauseTransferBtn.disabled = true;
    if (activeCardTitleEl) activeCardTitleEl.textContent = `Cancelling: ${activeJobRef.fileName}`;
    if (activeCardDetailEl) activeCardDetailEl.textContent = 'Waiting for this file to stop…';
    if (recentActivityEl) recentActivityEl.textContent = `${activeJobRef.fileName}: cancelling transfer…`;

    activeJobRef.cancellation = CancelActiveTransfer().catch((cancelErr) => {
        if (recentActivityEl) {
            recentActivityEl.textContent = `${activeJobRef.fileName}: could not cancel transfer. ${describeTransferFailure(cancelErr)}`;
        }
        return false;
    });
    if (!await activeJobRef.cancellation && runningTransferJob === activeJobRef) {
        activeJobRef.cancellation = undefined;
        const lastSnapshot = activeJobRef.lastProgress;
        if (lastSnapshot) {
            updateProgressCard(lastSnapshot);
            if (pauseTransferBtn) pauseTransferBtn.disabled = lastSnapshot.phase !== 'Sending chunks';
        }
    }
});

pullSelectedBtn?.addEventListener('click', async () => {
    if (transferBusyFlag) return;
    if (chosenEntryPaths.size === 0 || !targetPeerAddress || targetPeerId === '__all__') {
        if (recentActivityEl) recentActivityEl.textContent = 'Select file(s) and one specific online peer to pull from.';
        return;
    }
    const targetFiles = flattenSelectedFiles();
    if (targetFiles.length === 0) {
        if (recentActivityEl) recentActivityEl.textContent = 'The selected folder has no files to pull.';
        return;
    }
    markTransferActive(true);
    const pullOutcomes: string[] = [];
    try {
        for (const fileRelPath of targetFiles) {
            try {
                const pullOutcome = await PullFileFromPeer(targetPeerAddress, fileRelPath);
                if (pullOutcome.keepLocal) pullOutcomes.push(`Pull ${fileRelPath}: local version is already newer.`);
                else if (pullOutcome.conflictFile) pullOutcomes.push(`Pull ${fileRelPath}: conflict preserved at ${pullOutcome.conflictFile}.`);
                else pullOutcomes.push(`Pulled ${fileRelPath}: fetched ${pullOutcome.chunksSent}/${pullOutcome.totalChunks} chunks (${pullOutcome.chunkBytesSent} bytes).`);
            } catch (pullErr) {
                pullOutcomes.push(`Pull ${fileRelPath} failed: ${describeTransferFailure(pullErr)}`);
            }
        }
        await reloadWorkspaceFiles();
    } finally {
        markTransferActive(false);
        if (recentActivityEl) recentActivityEl.textContent = pullOutcomes.join('\n');
    }
});

rebuildSelectedBtn?.addEventListener('click', async () => {
    if (transferBusyFlag) return;
    if (chosenEntryPaths.size === 0) {
        if (recentActivityEl) recentActivityEl.textContent = 'Select file(s) to reconstruct and verify.';
        return;
    }
    const targetFiles = flattenSelectedFiles();
    if (targetFiles.length === 0) {
        if (recentActivityEl) recentActivityEl.textContent = 'The selected folder has no files to reconstruct.';
        return;
    }
    markTransferActive(true);
    const rebuildOutcomes: string[] = [];
    try {
        for (const fileRelPath of targetFiles) {
            try {
                await ReconstructStoredFileContents(fileRelPath);
                rebuildOutcomes.push(`Reconstructed and verified ${fileRelPath} in Reconstructed Files.`);
            } catch (rebuildErr) {
                rebuildOutcomes.push(`Reconstruct ${fileRelPath} failed: ${rebuildErr}`);
            }
        }
    } finally {
        markTransferActive(false);
        if (recentActivityEl) recentActivityEl.textContent = rebuildOutcomes.join('\n');
    }
});

syncSelectedBtn?.addEventListener('click', () => { void dispatchSelectedSync(false); });
sendWholeBtn?.addEventListener('click', () => { void dispatchSelectedSync(true); });

window.addEventListener('mousemove', (mouseMoveEvt) => {
    if (!dragSelectActive) return;
    const hoveredNode = document.elementFromPoint(mouseMoveEvt.clientX, mouseMoveEvt.clientY);
    const hoveredRowEl = hoveredNode?.closest<HTMLTableRowElement>('#synced-file-list tr[data-entry-name]');
    const hoveredEntryPath = hoveredRowEl?.dataset.entryName;
    if (!hoveredEntryPath) return;
    if (!dragMovedRows && dragAnchorPath) {
        if (hoveredEntryPath === dragAnchorPath) return;
        dragMovedRows = true;
        updateEntrySelection(dragAnchorPath, dragSelectCheck);
    }
    if (dragMovedRows) {
        updateEntrySelection(hoveredEntryPath, dragSelectCheck);
    }
});
window.addEventListener('mouseup', (mouseUpEvt) => {
    if (mouseUpEvt.button === 0 || dragSelectActive) stopDragSelection();
});
window.addEventListener('blur', stopDragSelection);

document.getElementById('sync-dashboard-panel')?.addEventListener('click', (clickEvt) => {
    if (chosenEntryPaths.size === 0) return;
    if (skipNextRowClick) {
        skipNextRowClick = false;
        return;
    }
    const targetNode = clickEvt.target as HTMLElement | null;
    if (!targetNode) return;
    if (targetNode.closest('#synced-file-list tr, #sync-destination-section, .header-actions, .file-table-tools, .folder-breadcrumbs, .file-actions-menu, button, input, select, label, summary, a, [role="menu"], [role="listbox"]')) {
        return;
    }
    chosenEntryPaths.clear();
    syncSelectionDisplay();
});

document.addEventListener('pointerdown', (pointerEvt) => {
    const targetNode = pointerEvt.target;
    if (targetNode instanceof Node && !openContextMenuEl?.contains(targetNode) && !contextMenuOwnerBtn?.contains(targetNode)) {
        dismissContextMenu();
    }
});
document.addEventListener('keydown', (keyDownEvt) => {
    if (keyDownEvt.key === 'Escape') dismissContextMenu();
});

searchQueryInputEl?.addEventListener('input', () => {
    activeSearchText = searchQueryInputEl.value.trim().toLocaleLowerCase();
    lastRenderedSignature = '';
    void reloadWorkspaceFiles();
});
statusFilterEl?.addEventListener('change', () => {
    activeStatusKey = statusFilterEl.value;
    refreshFilterBadge();
    syncFilterDropdowns();
    lastRenderedSignature = '';
    void reloadWorkspaceFiles();
});
dateFilterEl?.addEventListener('change', () => {
    activeDateKey = dateFilterEl.value;
    if (customDateBoxEl) customDateBoxEl.hidden = activeDateKey !== 'custom';
    refreshFilterBadge();
    syncFilterDropdowns();
    lastRenderedSignature = '';
    void reloadWorkspaceFiles();
});
typeFilterEl?.addEventListener('change', () => {
    activeTypeKey = typeFilterEl.value;
    refreshFilterBadge();
    syncFilterDropdowns();
    lastRenderedSignature = '';
    void reloadWorkspaceFiles();
});
sizeFilterEl?.addEventListener('change', () => {
    activeSizeKey = sizeFilterEl.value;
    refreshFilterBadge();
    syncFilterDropdowns();
    lastRenderedSignature = '';
    void reloadWorkspaceFiles();
});
for (const dateBoundInputEl of [dateFromInputEl, dateToInputEl]) {
    dateBoundInputEl?.addEventListener('change', () => {
        lastRenderedSignature = '';
        void reloadWorkspaceFiles();
    });
}

for (const selectNodeEl of [statusFilterEl, typeFilterEl, dateFilterEl, sizeFilterEl]) {
    attachCustomDropdown(selectNodeEl);
}

document.addEventListener('pointerdown', (pointerEvt) => {
    const targetNode = pointerEvt.target as Node | null;
    if (!targetNode || !(targetNode as Element).closest?.('.filter-dropdown')) {
        collapseFilterDropdowns();
    }
});

document.getElementById('clear-filters-button')?.addEventListener('click', () => {
    if (statusFilterEl) statusFilterEl.value = '';
    activeStatusKey = '';
    if (typeFilterEl) typeFilterEl.value = '';
    activeTypeKey = '';
    if (dateFilterEl) dateFilterEl.value = 'all';
    activeDateKey = 'all';
    if (dateFromInputEl) dateFromInputEl.value = '';
    if (dateToInputEl) dateToInputEl.value = '';
    if (customDateBoxEl) customDateBoxEl.hidden = true;
    if (sizeFilterEl) sizeFilterEl.value = '';
    activeSizeKey = '';
    syncFilterDropdowns();
    refreshFilterBadge();
    lastRenderedSignature = '';
    void reloadWorkspaceFiles();
});

document.addEventListener('pointerdown', (pointerEvt) => {
    if (!filterPopoverEl?.open) return;
    if (!(pointerEvt.target instanceof Node) || !filterPopoverEl.contains(pointerEvt.target)) {
        filterPopoverEl.open = false;
        filterPopoverEl.removeAttribute('open');
    }
});
document.addEventListener('keydown', (keyDownEvt) => {
    if (keyDownEvt.key === 'Escape' && filterPopoverEl?.open) {
        filterPopoverEl.open = false;
        filterPopoverEl.removeAttribute('open');
    }
});

reloadFilesBtn?.addEventListener('click', async () => {
    const refreshStartMs = performance.now();
    const listStatusEl = document.getElementById('file-list-status');
    if (filterPopoverEl) {
        filterPopoverEl.open = false;
        filterPopoverEl.removeAttribute('open');
    }
    reloadFilesBtn.disabled = true;
    reloadFilesBtn.classList.add('is-refreshing');
    reloadFilesBtn.setAttribute('aria-busy', 'true');
    if (reloadFilesTextEl) reloadFilesTextEl.textContent = 'Refreshing…';
    filePanelSectionEl?.classList.add('is-refreshing');
    if (refreshOverlayEl) refreshOverlayEl.hidden = false;
    if (listStatusEl) listStatusEl.textContent = 'Refreshing Synced Files folder…';

    if (searchQueryInputEl) searchQueryInputEl.value = '';
    activeSearchText = '';
    if (statusFilterEl) statusFilterEl.value = '';
    activeStatusKey = '';
    if (dateFilterEl) dateFilterEl.value = 'all';
    activeDateKey = 'all';
    if (typeFilterEl) typeFilterEl.value = '';
    activeTypeKey = '';
    if (sizeFilterEl) sizeFilterEl.value = '';
    activeSizeKey = '';
    if (dateFromInputEl) dateFromInputEl.value = '';
    if (dateToInputEl) dateToInputEl.value = '';
    if (customDateBoxEl) customDateBoxEl.hidden = true;
    refreshFilterBadge();
    syncFilterDropdowns();
    chosenEntryPaths.clear();
    syncSelectionDisplay();
    lastRenderedSignature = '';

    try {
        await new Promise<void>((resolveFn) => requestAnimationFrame(() => requestAnimationFrame(() => resolveFn())));
        await reloadWorkspaceFiles();
        const remainingDelayMs = 400 - (performance.now() - refreshStartMs);
        if (remainingDelayMs > 0) await new Promise((resolveFn) => window.setTimeout(resolveFn, remainingDelayMs));
    } finally {
        reloadFilesBtn.disabled = false;
        reloadFilesBtn.classList.remove('is-refreshing');
        reloadFilesBtn.removeAttribute('aria-busy');
        if (reloadFilesTextEl) reloadFilesTextEl.textContent = 'Refresh';
        filePanelSectionEl?.classList.remove('is-refreshing');
        if (refreshOverlayEl) refreshOverlayEl.hidden = true;
    }
});

document.getElementById('new-folder-button')?.addEventListener('click', async () => {
    const enteredFolderName = await showPromptDialog({
        title: 'New Folder',
        message: 'Enter a name for the new folder:',
        placeholder: 'Folder name',
        confirmLabel: 'Create Folder',
    });
    if (!enteredFolderName || !enteredFolderName.trim()) return;
    const cleanFolderName = enteredFolderName.trim().replace(/[\\/]+/g, '');
    const targetFolderPath = openDirectoryPath ? `${openDirectoryPath}/${cleanFolderName}` : cleanFolderName;
    try {
        await CreateSyncFolder(targetFolderPath);
        lastRenderedSignature = '';
        await reloadWorkspaceFiles();
        if (recentActivityEl) recentActivityEl.textContent = `Created folder ${targetFolderPath}.`;
    } catch (createFolderErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Cannot create folder: ${createFolderErr}`;
    }
});

document.getElementById('add-folder-button')?.addEventListener('click', async () => {
    const addFolderBtnEl = document.getElementById('add-folder-button') as HTMLButtonElement | null;
    const captionSpanEl = addFolderBtnEl?.querySelector('span:last-child');
    const savedCaptionStr = captionSpanEl?.textContent ?? 'Add Folder';
    if (addFolderBtnEl) addFolderBtnEl.disabled = true;
    if (captionSpanEl) captionSpanEl.textContent = 'Adding...';
    try {
        const folderImportOutcome = await ImportSelectedWorkspaceFolder();
        lastRenderedSignature = '';
        await reloadWorkspaceFiles();
        if (folderImportOutcome.names.length) {
            chosenEntryPaths.clear();
            folderImportOutcome.names.forEach((entryName) => chosenEntryPaths.add(entryName));
            activeSelectionOrigin = 'Folder picker — Synced Files';
            syncSelectionDisplay();
            if (recentActivityEl) {
                recentActivityEl.textContent = `Added folder ${folderImportOutcome.names.join(', ')} to Synced Files.`;
            }
        }
        if (folderImportOutcome.errors.length && recentActivityEl) {
            recentActivityEl.textContent = folderImportOutcome.errors.join('\n');
        }
    } catch (addFolderErr) {
        if (recentActivityEl) recentActivityEl.textContent = `Cannot add folder: ${addFolderErr}`;
    } finally {
        if (addFolderBtnEl) addFolderBtnEl.disabled = false;
        if (captionSpanEl) captionSpanEl.textContent = savedCaptionStr;
    }
});

addFilesTriggerBtn?.addEventListener('click', () => { void promptImportFiles(); });
document.getElementById('empty-add-files')?.addEventListener('click', (clickEvt) => {
    void promptImportFiles(clickEvt.currentTarget as HTMLButtonElement);
});
document.getElementById('select-all-files')?.addEventListener('change', (changeEvt) => {
    const selectAllChecked = (changeEvt.currentTarget as HTMLInputElement).checked;
    document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]').forEach((boxEl) => {
        if (selectAllChecked) chosenEntryPaths.add(boxEl.value);
        else chosenEntryPaths.delete(boxEl.value);
    });
    activeSelectionOrigin = 'Synced Files';
    syncSelectionDisplay();
});

// Mirror Live Activity updates and technical errors into the Settings log store.
if (recentActivityEl) {
    const feedMutationObserver = new MutationObserver(() => {
        const fullTextStr = recentActivityEl.textContent?.trim() ?? '';
        if (!fullTextStr || fullTextStr === 'No recent activity') return;
        const headLineStr = fullTextStr.split('\n')[0] ?? fullTextStr;
        appendActivityFeedEntry('Workspace', headLineStr);
        if (/^(failed|cannot|could not|error)/i.test(headLineStr)) {
            appendSystemLog('error', headLineStr);
        } else if (/offline|conflict|unavailable|not confirmed/i.test(headLineStr)) {
            appendSystemLog('warn', headLineStr);
        }
    });
    feedMutationObserver.observe(recentActivityEl, { childList: true, characterData: true, subtree: true });
}

if (rawErrorTextEl) {
    const errorMutationObserver = new MutationObserver(() => {
        const errorBlockStr = rawErrorTextEl.textContent?.trim() ?? '';
        if (!errorBlockStr) return;
        for (const errLineStr of errorBlockStr.split('\n')) {
            appendSystemLog('error', errLineStr);
        }
    });
    errorMutationObserver.observe(rawErrorTextEl, { childList: true, characterData: true, subtree: true });
}

window.addEventListener('error', (errorEvt) => {
    appendSystemLog('error', errorEvt.message || 'Unhandled window error');
});
window.addEventListener('unhandledrejection', (rejectionEvt) => {
    appendSystemLog('error', String(rejectionEvt.reason ?? 'Unhandled promise rejection'));
});
appendSystemLog('info', 'FileSync UI initialized');

// Subscribe to native file drops and Wails backend events when available.
if (runtimeBusReady()) {
    OnFileDrop((dropPosX, dropPosY, droppedOsPaths) => {
        const dropTargetEl = document.elementFromPoint(dropPosX, dropPosY);
        const targetFolderRow = dropTargetEl?.closest<HTMLElement>('[data-folder-path]');
        if (targetFolderRow?.dataset.folderPath !== undefined) {
            void importDroppedEntries(droppedOsPaths, targetFolderRow.dataset.folderPath);
            return;
        }
        if (dropTargetEl?.closest('.file-details')) {
            void importDroppedEntries(droppedOsPaths, openDirectoryPath);
        }
    }, true);

    EventsOn('system-log', (logPayloadObj: BackendLogPayload) => {
        const normalizedLevel: SystemLogLevel = ['info', 'warn', 'error'].includes(logPayloadObj.level)
            ? logPayloadObj.level
            : 'info';
        const trimmedSource = logPayloadObj.source?.trim();
        const trimmedMsg = logPayloadObj.message?.trim();
        if (!trimmedMsg) return;
        appendSystemLog(normalizedLevel, trimmedSource ? `[${trimmedSource}] ${trimmedMsg}` : trimmedMsg);
    });

    EventsOn('transfer-progress', (progressPayload: OutgoingProgressPayload) => {
        updateProgressCard(progressPayload);
        if (progressPayload.phase === 'complete' || progressPayload.phase === 'failed') {
            const summaryLabelStr = `${progressPayload.fileName} (${progressPayload.chunksSent}/${progressPayload.totalChunks} chunks)`;
            appendActivityFeedEntry(progressPayload.phase === 'complete' ? 'Transfer' : 'Transfer Error', summaryLabelStr);
            if (progressPayload.phase === 'failed') {
                appendSystemLog('error', `Transfer failed: ${summaryLabelStr}`);
            }
        }
    });

    EventsOn('file-change', (changedEntryPath: string) => {
        void reloadWorkspaceFiles();
        pushRecentActivityLine(changedEntryPath);
        appendActivityFeedEntry('Watcher', changedEntryPath);
        appendSystemLog('info', `File watcher event: ${changedEntryPath}`);
    });

    EventsOn('file-received', (receiptSummaryStr: string) => {
        void reloadWorkspaceFiles();
        pushRecentActivityLine(receiptSummaryStr);
        appendActivityFeedEntry('Receive', receiptSummaryStr);
    });

    EventsOn('auto-sync-result', (autoSyncSummaryStr: string) => {
        void reloadWorkspaceFiles();
        pushRecentActivityLine(autoSyncSummaryStr);
        appendActivityFeedEntry('Auto-Sync', autoSyncSummaryStr);
        appendSystemLog('info', autoSyncSummaryStr);
    });

    EventsOn('conflict-detected', (conflictedFilePath: string) => {
        appendActivityFeedEntry('Conflict', `Conflict detected for ${conflictedFilePath}`);
        appendSystemLog('warn', `Synchronization conflict detected for ${conflictedFilePath}`);
        void reloadWorkspaceFiles();
    });

    EventsOn('conflict-resolved', (resolvedFilePath: string) => {
        appendActivityFeedEntry('Conflict', `Resolved conflict for ${resolvedFilePath}`);
        void reloadWorkspaceFiles();
    });

    EventsOn('settings-updated', () => {
        void syncSettingsReadout();
        void reloadWorkspaceFiles();
        appendSystemLog('info', 'Workspace settings updated');
    });
}

window.addEventListener('filesync:conflict-resolved', () => { void reloadWorkspaceFiles(); });
window.addEventListener('filesync:settings-updated', () => { void syncSettingsReadout(); });

// Start periodic workspace, registration, and countdown polling.
void reloadWorkspaceFiles();
syncActionAvailability();
void pollRegistrationState();

const fileRefreshIntervalId = window.setInterval(() => { void reloadWorkspaceFiles(); }, 2000);
const regPollIntervalId = window.setInterval(() => { void pollRegistrationState(); }, 5000);
const pairTimerIntervalId = window.setInterval(updatePairingTimer, 1000);
const lockoutTimerIntervalId = window.setInterval(updateLockoutNotice, 1000);
const retryTimerIntervalId = window.setInterval(updateRetryNotice, 1000);

window.addEventListener('beforeunload', () => {
    window.clearInterval(fileRefreshIntervalId);
    window.clearInterval(regPollIntervalId);
    window.clearInterval(pairTimerIntervalId);
    window.clearInterval(lockoutTimerIntervalId);
    window.clearInterval(retryTimerIntervalId);
});

// Initialize secondary panels.
setupConflictPanel();
setupArchivePanel();
setupSettingsPage();
