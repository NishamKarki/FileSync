// Author: Rabindra Neupane
// Main FileSync window: file table, peers, live activity, and sync dock.
// Nisham, Rabindra and Santosh all have parts in here, marked by name below.

// Go functions from app.go that Wails makes available to the frontend
import {
    ImportSelectedWorkspaceFiles,
    ImportSelectedWorkspaceFolder,
    AddDroppedFilesToFolder,
    ArchiveSyncedFile,
    CancelActiveTransfer,
    CreateSyncFolder,
    DeleteSyncedFolder,
    ListSyncedFiles,
    MoveSyncedEntry,
    OpenSyncedFile,
    OpenSyncedFilesFolder,
    RenameSyncedEntry,
    SaveSyncedFileToComputer,
    DiscoverSyncPeerDevices,
    SendWholeFileToPeer,
    SyncFileWithPeer,
    PullFileFromPeer,
    ReconstructStoredFileContents,
    GetChunkSize,
    SetChunkSize,
    GetAutoSync,
    SetAutoSync,
    SetTransferPaused,
    GetFileSyncStatuses,
    ConfigureCoordinatorConnection,
    SwitchToClientMode,
    DisconnectFromCoordinator,
    ForgetCoordinatorRegistration,
    ReconnectToCoordinator,
    GetRegistrationStatus,
    GetRegisteredDevices,
    StartCoordinatorPairing,
    StopCoordinatorRegistry,
    StopCoordinatorPairing,
    GetCoordinatorPairingStatus,
    SetCoordinatorOptions,
    RemoveRegisteredDevice
} from '../wailsjs/go/main/App';

// EventsOn listens for events sent from Go, like the file changes from fileWatcher.go
import { EventsOn, OnFileDrop } from '../wailsjs/runtime/runtime';

import './main-window.css';

import {
    Activity,
    AlertTriangle,
    Archive,
    ArrowLeftRight,
    CheckCircle2,
    ChevronDown,
    ChevronRight,
    Download,
    File as FileIcon,
    Folder,
    FolderPlus,
    FolderSync,
    Network,
    Plus,
    RefreshCw,
    Search,
    Send,
    Settings,
    SlidersHorizontal,
    Trash2,
    createLucideIcon,
    mountIcon,
} from './icons';

// Santosh Tripathee - conflict notification and modal dialog
import { setupConflictPanel } from './conflict-panel';
// Santosh Tripathee - archive panel and settings page
import { setupArchivePanel } from './archive-panel';
import { setupSettingsPage } from './settings-page';
import { showConfirmDialog, showPromptDialog, showToast } from './ui-dialog';
import {
    type SystemLogLevel,
    appendActivityFeedEntry,
    appendSystemLog,
} from './monitoring-store';

// Desktop utility shell markup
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

// Mount uniform 16px Lucide stroke icons into every fixed UI slot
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

// Find the activity card that moves between desktop and compact layouts.
const liveActivityCard = document.getElementById('live-activity-card');
// Find where activity belongs when the workspace is narrow.
const workspaceActivityAnchor = document.getElementById('workspace-activity-anchor');
// Find the sidebar card that sits below activity on desktop.
const localNodeCard = document.querySelector<HTMLElement>('.local-node-card');
// Use the compact-layout breakpoint to place the activity card.
const responsiveActivityMediaQuery = window.matchMedia('(max-width: 720px)');

// placeLiveActivity keeps activity in the sidebar on desktop and in the workspace on compact layouts.
function placeLiveActivity() {
    if (!liveActivityCard || !workspaceActivityAnchor || !localNodeCard) return;
    // Keep the sidebar navigation compact on small screens by moving activity above the transfer dock.
    if (responsiveActivityMediaQuery.matches) {
        workspaceActivityAnchor.appendChild(liveActivityCard);
        return;
    }
    // Keep the activity feed in the requested sidebar space above the local-node summary.
    localNodeCard.parentElement?.insertBefore(liveActivityCard, localNodeCard);
}

placeLiveActivity();
responsiveActivityMediaQuery.addEventListener('change', placeLiveActivity);

type DashboardTab = 'sync' | 'connections';

// Map each workspace tab to its panel and header text.
const dashboardTabConfig: Record<DashboardTab, { tabID: string; panelID: string; title: string; subtitle: string }> = {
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

// Rabindra Neupane
// Switches between the Sync Workspace and Connections panels and updates tab accessibility state.
function showDashboardTab(selectedTab: DashboardTab) {
    // Update the visible panel and its corresponding tab together.
    for (const [tabKey, config] of Object.entries(dashboardTabConfig) as [DashboardTab, typeof dashboardTabConfig[DashboardTab]][]) {
        // Check whether this tab is the one the user selected.
        const isActive = tabKey === selectedTab;
        // Find the navigation button to update its selected state.
        const tabButton = document.getElementById(config.tabID);
        // Find the panel controlled by the navigation button.
        const panel = document.getElementById(config.panelID);
        if (panel) panel.hidden = !isActive;
        if (tabButton) {
            tabButton.classList.toggle('active-tab', isActive);
            tabButton.setAttribute('aria-selected', String(isActive));
        }
    }
    // Read the header labels for the newly active tab.
    const activeConfig = dashboardTabConfig[selectedTab];
    // Find the workspace heading to display the active view.
    const workspaceTitleElement = document.getElementById('workspace-title');
    if (workspaceTitleElement) workspaceTitleElement.textContent = activeConfig.title;
    // Find the subtitle that describes the active workspace.
    const workspaceSubtitleElement = document.getElementById('workspace-subtitle');
    if (workspaceSubtitleElement) workspaceSubtitleElement.textContent = activeConfig.subtitle;
}

document.getElementById('sync-dashboard-tab')?.addEventListener('click', () => showDashboardTab('sync'));
document.getElementById('connections-tab')?.addEventListener('click', () => showDashboardTab('connections'));
document.getElementById('open-connections-button')?.addEventListener('click', () => showDashboardTab('connections'));

// Opens Connections and focuses the local node's active role setting without changing it.
function openLocalNodeSettings() {
    // Show the Connections view before locating its role selector.
    showDashboardTab('connections');
    const roleSelect = document.querySelector<HTMLSelectElement>('#node-role-select');
    const roleBar = roleSelect?.closest<HTMLElement>('.role-selector-bar');
    window.requestAnimationFrame(() => {
        roleBar?.scrollIntoView({ behavior: 'smooth', block: 'center' });
        roleBar?.classList.add('role-card-target');
        roleSelect?.focus({ preventScroll: true });
        window.setTimeout(() => roleBar?.classList.remove('role-card-target'), 1400);
    });
}

localNodeCard?.addEventListener('click', openLocalNodeSettings);
localNodeCard?.addEventListener('keydown', (keyEvent: KeyboardEvent) => {
    // Support keyboard activation for the shortcut card.
    if (keyEvent.key !== 'Enter' && keyEvent.key !== ' ') return;
    keyEvent.preventDefault();
    openLocalNodeSettings();
});

// Find the splitter used to resize the sidebar.
const sidebarResizeHandle = document.getElementById('sidebar-resize-handle');
// Keep the sidebar wide enough for navigation controls.
const minimumSidebarWidth = 200;
// Leave usable room for the main workspace.
const maximumSidebarWidth = 380;

// Stores the preferred sidebar width so the desktop layout stays familiar after a restart.
function setSidebarWidth(nextWidth: number) {
    // Clamp the requested width so the navigation remains usable without crowding the workspace.
    const sidebarWidth = Math.min(maximumSidebarWidth, Math.max(minimumSidebarWidth, Math.round(nextWidth)));
    document.documentElement.style.setProperty('--sidebar-width', `${sidebarWidth}px`);
    window.localStorage.setItem('filesync-sidebar-width', String(sidebarWidth));
}

// Restore a previously selected sidebar width when the desktop window starts.
const savedSidebarWidth = Number(window.localStorage.getItem('filesync-sidebar-width'));
if (Number.isFinite(savedSidebarWidth)) setSidebarWidth(savedSidebarWidth);

sidebarResizeHandle?.addEventListener('pointerdown', pointerEvent => {
    // Ignore resizing on compact layouts where the sidebar becomes a top bar.
    if (window.matchMedia('(max-width: 720px)').matches) return;
    // Track pointer movement until the mouse or finger is released.
    sidebarResizeHandle.setPointerCapture(pointerEvent.pointerId);
    document.body.classList.add('is-resizing-sidebar');
    // Use the pointer position to update the sidebar width during the drag.
    const resizeSidebar = (moveEvent: PointerEvent) => setSidebarWidth(moveEvent.clientX);
    // Release the resize listeners when the drag ends.
    const stopResizingSidebar = () => {
        document.body.classList.remove('is-resizing-sidebar');
        sidebarResizeHandle.removeEventListener('pointermove', resizeSidebar);
        sidebarResizeHandle.removeEventListener('pointerup', stopResizingSidebar);
        sidebarResizeHandle.removeEventListener('pointercancel', stopResizingSidebar);
    };
    sidebarResizeHandle.addEventListener('pointermove', resizeSidebar);
    sidebarResizeHandle.addEventListener('pointerup', stopResizingSidebar);
    sidebarResizeHandle.addEventListener('pointercancel', stopResizingSidebar);
});

sidebarResizeHandle?.addEventListener('keydown', (keyEvent: KeyboardEvent) => {
    // Support precise keyboard resizing for accessibility.
    if (keyEvent.key !== 'ArrowLeft' && keyEvent.key !== 'ArrowRight') return;
    keyEvent.preventDefault();
    // Read the actual sidebar width before calculating a keyboard resize.
    const currentWidth = Number.parseInt(getComputedStyle(document.documentElement).getPropertyValue('--sidebar-width'), 10) || 220;
    setSidebarWidth(currentWidth + (keyEvent.key === 'ArrowRight' ? 12 : -12));
});

// Rabindra Neupane
// Scans the local network for a coordinator when the user clicks Find Coordinator.
async function findCoordinator() {
    if (coordinatorSearchRunning) return;
    coordinatorSearchRunning = true;
    showingDiscovery = true;
    selectedDeviceAddress = null;

    const resultsEl = document.getElementById('coordinator-search-results');
    if (resultsEl) resultsEl.textContent = 'Searching for coordinators...';

    const triggerBtn = document.querySelector<HTMLButtonElement>('#find-coordinator-button');
    if (triggerBtn) triggerBtn.disabled = true;

    try {
        const peers = await DiscoverSyncPeerDevices();
        if (showingDiscovery) {
            renderDevices((peers || []).filter(item => item.coordinator));
        }
    } catch (err) {
        if (showingDiscovery && resultsEl) {
            resultsEl.textContent = `Coordinator search failed: ${err}`;
        }
    } finally {
        coordinatorSearchRunning = false;
        if (triggerBtn) triggerBtn.disabled = false;
    }
}
document.getElementById('find-coordinator-button')?.addEventListener('click', () => { void findCoordinator(); });

let selectedDeviceAddress: string | null = null;
let selectedDeviceID: string | null = null;
let showingDiscovery = false;
let coordinatorSearchRunning = false;
let registrationRefreshRunning = false;
let registrationSettingsLoaded = false;
let registrationSettingsEdited = false;
let ownDeviceID = '';
let ownDeviceName = '';
let ownDeviceAddress = '';
let ownDeviceIsCoordinator = false;
let pairingExpiresAt = 0;
let activePairingCode = '';
let pairingBlockedUntil = 0;
let pairingAttemptsRemaining = 5;
let registrationTabInitialized = false;
let lastLoggedRegistrationState = '';
let latestRegisteredDevices: ListedDevice[] = [];
let registrationRetryUntil = 0;
let localRegistrationIsReady = false;
let clientPairingFieldsOpen = false;
let latestRegistrationState = 'not-configured';
let latestCoordinatorAddress = '';
let latestDiscoverable = true;

type ListedDevice = { id: string; name: string; ip: string; port: number; online: boolean; lastSeen?: string; coordinator?: boolean };

// Rabindra Neupane
// Formats a device IP and port into a dialable host:port address, bracketing IPv6 addresses.
function listedDeviceAddress(device: ListedDevice): string {
    // Wrap IPv6 addresses in brackets before adding the port.
    return device.ip.includes(':') ? `[${device.ip}]:${device.port}` : `${device.ip}:${device.port}`;
}

// Rabindra Neupane
// Updates the selected target peer (or all online peers) and syncs the choice to Go.
function selectSyncDestination(selectedValue: string) {
    // Find the line that shows where the files will be sent.
    const destinationStatusElement = document.getElementById('sync-destination-status');
    if (selectedValue === '__all__') {
        // Count all reachable peers except this device.
        const onlinePeerCount = latestRegisteredDevices.filter(device => device.online && device.id !== ownDeviceID).length;
        selectedDeviceID = '__all__';
        selectedDeviceAddress = '__all__';
        if (destinationStatusElement) {
            destinationStatusElement.textContent = `Selected: All online peers (${onlinePeerCount})`;
        }
        renderPeerPicker(latestRegisteredDevices);
        updateTransferActionAvailability();
        if (autoSyncCheckbox?.checked) void syncAutoSyncSetting();
        return;
    }
    // Find the chosen peer only if it is still online.
    const selectedDevice = latestRegisteredDevices.find(device => device.id === selectedValue && device.online);
    selectedDeviceID = selectedDevice?.id ?? null;
    selectedDeviceAddress = selectedDevice ? listedDeviceAddress(selectedDevice) : null;

    if (destinationStatusElement) {
        destinationStatusElement.textContent = selectedDevice
            ? `Selected: ${selectedDevice.name || 'Unknown device'} (${selectedDeviceAddress})`
            : 'Choose an online destination.';
    }
    renderPeerPicker(latestRegisteredDevices);
    updateTransferActionAvailability();
    if (autoSyncCheckbox?.checked) void syncAutoSyncSetting();
}

// Rabindra Neupane
// Refreshes the active sync destination readout when registered device availability changes.
function renderSyncDestinations(devices: ListedDevice[]) {
    latestRegisteredDevices = devices;
    // Find the destination label to update after refreshing peers.
    const destinationStatusElement = document.getElementById('sync-destination-status');
    if (!destinationStatusElement) return;

    // Offer only reachable peers other than this device.
    const onlinePeers = devices.filter(device => device.online && device.id !== ownDeviceID);
    // Keep the broadcast selection while at least one peer is online.
    if (selectedDeviceID === '__all__' && onlinePeers.length > 0) {
        selectedDeviceAddress = '__all__';
        destinationStatusElement.textContent = `Selected: All online peers (${onlinePeers.length})`;
        renderPeerPicker(devices);
        updateTransferActionAvailability();
        return;
    }

    // Look up the previous selection in the refreshed online list.
    const selectedDevice = devices.find(device => device.id === selectedDeviceID && device.online);
    if (selectedDevice) {
        selectedDeviceAddress = listedDeviceAddress(selectedDevice);
        destinationStatusElement.textContent = `Selected: ${selectedDevice.name || 'Unknown device'} (${selectedDeviceAddress})`;
        renderPeerPicker(devices);
        updateTransferActionAvailability();
        return;
    }

    selectedDeviceID = null;
    selectedDeviceAddress = null;
    destinationStatusElement.textContent = onlinePeers.length > 0
        ? 'No destination selected.'
        : 'No other online devices are available.';
    renderPeerPicker(devices);
    updateTransferActionAvailability();
}

// Rabindra Neupane
// Dismisses the peer selection popover when a destination is chosen.
function closePeerPopover() {
    // Find the open destination popover before dismissing it.
    const peerPopover = document.getElementById('peer-picker-popover') as (HTMLElement & { hidePopover?: () => void }) | null;
    if (!peerPopover) return;
    try {
        peerPopover.hidePopover?.();
    } catch {
        // Ignore when already closed or unsupported.
    }
}

// Rabindra Neupane
// Builds the peer destination picker button and popover option list.
function renderPeerPicker(devices: ListedDevice[]) {
    // Find the button that opens the destination picker.
    const pickerTrigger = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    // Find the list where current destination choices are rendered.
    const peerPopover = document.getElementById('peer-picker-popover');
    if (!pickerTrigger || !peerPopover) return;

    // Limit the picker to online destinations other than this device.
    const onlinePeers = devices.filter(device => device.online && device.id !== ownDeviceID);
    // Match the selected ID to a peer that can still receive files.
    const chosenDevice = onlinePeers.find(device => device.id === selectedDeviceID);
    // Describe the current target or prompt the user to pick one.
    const triggerLabelText = selectedDeviceID === '__all__' && onlinePeers.length > 0
        ? `All online peers (${onlinePeers.length})`
        : chosenDevice
            ? `${chosenDevice.name || 'Unknown device'} — ${listedDeviceAddress(chosenDevice)}`
            : 'Select an online device';

    // Create the text portion of the destination trigger.
    const labelSpan = document.createElement('span');
    labelSpan.className = 'peer-picker-label';
    labelSpan.textContent = triggerLabelText;
    // Create a slot for the dropdown arrow.
    const chevronSlot = document.createElement('span');
    chevronSlot.className = 'icon-slot-16 peer-picker-chevron';
    chevronSlot.appendChild(createLucideIcon(ChevronDown, { size: 15 }));
    pickerTrigger.replaceChildren(labelSpan, chevronSlot);
    peerPopover.replaceChildren();

    if (onlinePeers.length === 0) {
        // Explain why the picker has no destinations.
        const emptyNotice = document.createElement('p');
        emptyNotice.className = 'muted-text';
        emptyNotice.textContent = 'No online peers are available.';
        peerPopover.appendChild(emptyNotice);
        return;
    }

    if (onlinePeers.length > 1) {
        // Add a single option that targets every online peer.
        const allPeersOption = document.createElement('button');
        allPeersOption.type = 'button';
        allPeersOption.className = 'peer-option';
        allPeersOption.classList.toggle('is-selected', selectedDeviceID === '__all__');
        allPeersOption.setAttribute('role', 'option');
        allPeersOption.setAttribute('aria-selected', String(selectedDeviceID === '__all__'));
        // Add an availability indicator to the broadcast option.
        const statusDot = document.createElement('span');
        statusDot.className = 'peer-dot';
        // Group the broadcast label and its supporting text.
        const optionCopy = document.createElement('span');
        // Name the option that sends to all available peers.
        const optionTitle = document.createElement('strong');
        optionTitle.textContent = `All online peers (${onlinePeers.length})`;
        // Explain that broadcast sends the files to every connected device.
        const optionDescription = document.createElement('small');
        optionDescription.textContent = 'Sync selected files to every connected device';
        optionCopy.append(optionTitle, optionDescription);
        allPeersOption.append(statusDot, optionCopy);
        allPeersOption.addEventListener('click', () => {
            selectSyncDestination(selectedDeviceID === '__all__' ? '' : '__all__');
            closePeerPopover();
        });
        peerPopover.appendChild(allPeersOption);
    }

    // Add a destination option for each online peer.
    for (const peerDevice of onlinePeers) {
        // Create a selectable option for this peer.
        const peerOption = document.createElement('button');
        peerOption.type = 'button';
        peerOption.className = 'peer-option';
        peerOption.classList.toggle('is-selected', peerDevice.id === selectedDeviceID);
        peerOption.setAttribute('role', 'option');
        peerOption.setAttribute('aria-selected', String(peerDevice.id === selectedDeviceID));
        // Add an online indicator for the reachable peer.
        const statusDot = document.createElement('span');
        statusDot.className = 'peer-dot';
        // Group the peer's name and address in the picker.
        const optionCopy = document.createElement('span');
        // Show the peer name first so users can identify their device.
        const deviceTitle = document.createElement('strong');
        deviceTitle.textContent = peerDevice.name || 'Unknown device';
        // Show the address and role as secondary information.
        const addressDetail = document.createElement('small');
        addressDetail.textContent = `${listedDeviceAddress(peerDevice)}${peerDevice.coordinator ? ' · Coordinator' : ''}`;
        optionCopy.append(deviceTitle, addressDetail);
        peerOption.append(statusDot, optionCopy);
        peerOption.addEventListener('click', () => {
            selectSyncDestination(peerDevice.id === selectedDeviceID ? '' : peerDevice.id);
            closePeerPopover();
        });
        peerPopover.appendChild(peerOption);
    }
}

document.getElementById('peer-picker-popover')?.addEventListener('toggle', toggleEventSource => {
    // Find the trigger so its expanded state follows the popover.
    const pickerTrigger = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    // Read the popover's reported state after it opens or closes.
    const popoverToggleEvent = toggleEventSource as ToggleEvent;
    pickerTrigger?.setAttribute('aria-expanded', String(popoverToggleEvent.newState === 'open'));
});

// Rabindra Neupane
// Formats an ISO timestamp into a short readable date and time for device tooltips.
function formatLastSeen(lastSeen: string): string {
    const dt = new Date(lastSeen);
    if (Number.isNaN(dt.getTime())) return lastSeen;
    return new Intl.DateTimeFormat(undefined, {
        year: 'numeric',
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
        second: '2-digit',
        timeZoneName: 'short',
    }).format(dt);
}

// Find the scroll area and keep three complete registered device cards in view.
const registeredDeviceList = document.getElementById('connected-devices');
const registeredDeviceListObserver = new ResizeObserver(sizeRegisteredDeviceList);
window.addEventListener('beforeunload', () => registeredDeviceListObserver.disconnect());

// Measure complete cards, including any wrapped details and coordinator controls.
function sizeRegisteredDeviceList() {
    if (!registeredDeviceList) return;

    // Leave short lists at their natural height.
    const devices = registeredDeviceList.children;
    const hasOverflow = devices.length > 3;
    registeredDeviceList.tabIndex = hasOverflow ? 0 : -1;
    if (!hasOverflow) {
        registeredDeviceList.style.maxHeight = '';
        return;
    }
    if (registeredDeviceList.clientWidth === 0) return;

    // Add the current scroll position so the cap stays fixed when the user scrolls.
    const thirdCardBottom = devices[2].getBoundingClientRect().bottom;
    const listTop = registeredDeviceList.getBoundingClientRect().top;
    const visibleHeight = thirdCardBottom - listTop + registeredDeviceList.scrollTop;
    registeredDeviceList.style.maxHeight = `${Math.ceil(visibleHeight)}px`;
}

// Measure new cards after a refresh and watch for layout changes.
function observeRegisteredDeviceList() {
    if (!registeredDeviceList) return;
    registeredDeviceListObserver.disconnect();
    registeredDeviceListObserver.observe(registeredDeviceList);
    for (const device of Array.from(registeredDeviceList.children).slice(0, 3)) {
        registeredDeviceListObserver.observe(device);
    }
    sizeRegisteredDeviceList();
}

// Rabindra Neupane
// Renders discovered coordinators or registered peer cards in the Connections tab.
function renderDevices(devices: ListedDevice[]) {
    // Send discovery results and registered peers to separate lists.
    const containerID = showingDiscovery ? 'coordinator-search-results' : 'connected-devices';
    // Find the list corresponding to discovery or registered devices.
    const devicesContainer = document.getElementById(containerID);
    if (!devicesContainer) return;
    // Keep the scroll position when refreshing the registered list.
    const previousScrollTop = devicesContainer.scrollTop;
    devicesContainer.replaceChildren();
    // Hide this device and list online peers before offline ones.
    const peerDevices = devices
        .filter(device => !ownDeviceID || device.id !== ownDeviceID)
        .sort((firstDevice, secondDevice) => Number(secondDevice.online) - Number(firstDevice.online));
    if (peerDevices.length === 0) {
        if (!showingDiscovery) renderSyncDestinations([]);
        devicesContainer.textContent = showingDiscovery ? 'No coordinator found. Start one on another computer or enter its address manually.' : 'No other registered devices yet.';
        if (!showingDiscovery) observeRegisteredDeviceList();
        return;
    }
    // Render a device card for each peer in the current list.
    for (const peerDevice of peerDevices) {
        // Format the network endpoint for this device.
        const deviceAddress = listedDeviceAddress(peerDevice);
        // Keep discovered coordinators clickable so clients can choose where to pair.
        const tooltip = peerDevice.lastSeen ? `Last seen: ${formatLastSeen(peerDevice.lastSeen)}\nDevice ID: ${peerDevice.id}` : '';
        if (showingDiscovery) {
            const deviceButton = document.createElement('button');
            deviceButton.type = 'button';
            deviceButton.className = 'device';
            deviceButton.disabled = !peerDevice.online;
            if (tooltip) deviceButton.title = tooltip;
            appendDetailRows(deviceButton, [
                ['Coordinator', peerDevice.name || 'Unknown device'],
                ['Address', deviceAddress],
                ['Status', 'Available — click to select']
            ]);
            deviceButton.addEventListener('click', () => {
                const roleSelect = document.querySelector<HTMLSelectElement>('#node-role-select');
                // Find the address field to fill with this discovery result.
                const coordinatorAddressInput = document.querySelector<HTMLInputElement>('#coordinator-address');
                if (!roleSelect || !coordinatorAddressInput) return;
                roleSelect.value = 'client';
                coordinatorAddressInput.disabled = false;
                coordinatorAddressInput.value = deviceAddress;
                clientPairingFieldsOpen = true;
                registrationSettingsEdited = true;
                updateCoordinatorSecurityControls(false);
                const pairingCodeField = document.querySelector<HTMLInputElement>('#pairing-code');
                pairingCodeField?.focus();
                // Find where to prompt the user to finish connecting.
                const registrationStatusElement = document.getElementById('registration-status');
                if (registrationStatusElement) registrationStatusElement.textContent = 'Coordinator selected. Enter its pairing code and click Connect.';
            });
            devicesContainer.appendChild(deviceButton);
            continue;
        }
        // Show registered peers as information cards. The workspace picker sets the sync destination.
        const deviceCard = document.createElement('div');
        deviceCard.className = 'registered-device-card';
        // Shade offline peers while keeping their details and management action available.
        deviceCard.classList.toggle('is-offline', !peerDevice.online);
        if (tooltip) deviceCard.title = tooltip;
        appendDetailRows(deviceCard, [
            ['Device name', peerDevice.name || 'Unknown device'],
            ['Device ID', peerDevice.id || 'Not assigned'],
            ['Address', deviceAddress],
            ['Status', peerDevice.online ? 'Online' : 'Offline'],
            ['Role', peerDevice.coordinator ? 'Coordinator' : 'Client']
        ]);
        // Group the registered device card and its management actions.
        const deviceEntry = document.createElement('div');
        deviceEntry.className = 'device-entry';
        deviceEntry.appendChild(deviceCard);
        if (ownDeviceIsCoordinator && !peerDevice.coordinator) {
            // Create the action that revokes this peer's registration.
            const removeButton = document.createElement('button');
            removeButton.type = 'button';
            removeButton.className = 'remove-device-button';
            removeButton.append(createLucideIcon(Trash2, { size: 13 }), document.createTextNode('Remove device'));
            removeButton.addEventListener('click', async () => {
                const confirmed = await showConfirmDialog({
                    title: 'Remove Registered Device?',
                    message: `Remove ${peerDevice.name || 'this device'} from the coordinator? It will need a new pairing code to reconnect.`,
                    confirmLabel: 'Remove Device',
                    variant: 'danger',
                });
                if (!confirmed) return;
                removeButton.disabled = true;
                try {
                    await RemoveRegisteredDevice(peerDevice.id);
                    if (selectedDeviceID === peerDevice.id) {
                        selectedDeviceID = null;
                        selectedDeviceAddress = null;
                    }
                    await refreshRegistration();
                } catch (removalError) {
                    showToast({ title: 'Cannot remove device', message: String(removalError), variant: 'error' });
                    removeButton.disabled = false;
                }
            });
            deviceEntry.appendChild(removeButton);
        }
        devicesContainer.appendChild(deviceEntry);
    }
    if (!showingDiscovery) {
        // Measure the new cards before restoring the list's position.
        observeRegisteredDeviceList();
        devicesContainer.scrollTop = previousScrollTop;
        renderSyncDestinations(peerDevices);
    }
}

// Rabindra Neupane
// Renders label/value metadata pairs inside a device or registration card.
function appendDetailRows(container: HTMLElement, pairs: string[][]) {
    container.replaceChildren();
    for (const [key, val] of pairs) {
        const line = document.createElement('div');
        line.className = 'registration-detail-row';

        const keyEl = document.createElement('span');
        keyEl.className = 'registration-detail-label';
        keyEl.textContent = `${key}:`;

        const valEl = document.createElement('span');
        valEl.className = 'registration-detail-value';
        valEl.textContent = val;

        line.append(keyEl, valEl);
        container.appendChild(line);
    }
}

// Identifies local startup failures before looking for remote connection errors.
function isLocalRegistrationError(connectionError: unknown): boolean {
    // Go prefixes database and registry initialization errors with this marker.
    return String(connectionError ?? '').includes('local registration startup failed:');
}

// Rabindra Neupane
// Turns raw coordinator/TLS error strings into plain guidance for the user.
function friendlyConnectionError(connectionError: unknown): string {
    // A local startup failure prevents both roles from connecting.
    if (isLocalRegistrationError(connectionError)) {
        return 'FileSync could not start registration on this device. Open Technical details for the cause.';
    }
    // Normalize error text before matching known connection problems.
    const errorMessage = String(connectionError ?? '').toLowerCase();
    if (errorMessage.includes('deadline exceeded') || errorMessage.includes('timed out')) {
        return 'Coordinator did not respond. Confirm FileSync is open and both computers are on the same network.';
    }
    if (errorMessage.includes('connection refused')) {
        return 'The computer was found, but FileSync is not accepting connections on port 8080.';
    }
    if (errorMessage.includes('pairing is closed')) {
        return 'Pairing is closed. Ask the coordinator to click Allow New Devices.';
    }
    if (errorMessage.includes('pairing code is invalid') || errorMessage.includes('pairing code is incorrect')) {
        return 'Incorrect pairing code. Check the code shown on the coordinator.';
    }
    if (errorMessage.includes('too many pairing attempts')) {
        return 'Too many incorrect pairing attempts. Wait five minutes before trying again.';
    }
    if (errorMessage.includes('authentication') || errorMessage.includes('not registered')) {
        return 'This device is not authenticated. Pair it with the coordinator again.';
    }
    if (errorMessage.includes('unavailable')) {
        return 'Coordinator unavailable. Check its address, firewall permission, and network connection.';
    }
    return String(connectionError ?? 'Connection failed.');
}

// Rabindra Neupane
// Turns peer file transfer errors into clear messages for the activity log.
function friendlyTransferError(transferError: unknown): string {
    // Normalize the transfer error before choosing an explanation.
    const errorMessage = String(transferError ?? '').toLowerCase();
    if (errorMessage.includes('deadline exceeded') || errorMessage.includes('timed out')) {
        return 'Destination device did not respond. Confirm FileSync is open and both computers are on the same network.';
    }
    if (errorMessage.includes('connection refused')) {
        return 'The destination was found, but FileSync is not accepting connections on port 8080.';
    }
    return String(transferError ?? 'Transfer failed.');
}

// Rabindra Neupane
// Updates the connection banner, status dot, and initial tab based on device registration.
function updateConnectionNavigation(registrationStatus: Awaited<ReturnType<typeof GetRegistrationStatus>>) {
    // Find the connection indicator in the navigation.
    const statusDot = document.getElementById('connection-tab-status');
    // Find the warning banner shown while disconnected.
    const connectionBanner = document.getElementById('connection-banner');
    // Find the banner text that explains the next step.
    const bannerMessage = document.getElementById('connection-banner-message');
    statusDot?.classList.toggle('status-online', registrationStatus.registered);
    statusDot?.classList.toggle('status-attention', !registrationStatus.registered);

    // Hide the warning as soon as this device is registered.
    if (connectionBanner) connectionBanner.hidden = registrationStatus.registered;
    if (bannerMessage && !registrationStatus.registered) {
        bannerMessage.textContent = registrationStatus.state === 'revoked'
            ? 'This registration was removed. Pair the device again in Connections.'
            : registrationStatus.state === 'pairing-required'
                ? 'Enter a valid pairing code in Connections before syncing.'
                : 'Finish connection setup before syncing files.';
    }

    if (!registrationTabInitialized) {
        showDashboardTab(registrationStatus.registered ? 'sync' : 'connections');
        registrationTabInitialized = true;
    }
}

// Rabindra Neupane
// Draws registration details, lockout timers, and retry notices in the Connections tab.
function renderRegistrationStatus(
    registrationContainer: HTMLElement,
    registrationStatus: Awaited<ReturnType<typeof GetRegistrationStatus>>
) {
    updateConnectionNavigation(registrationStatus);

    // Track pairing attempts and retry deadlines from the backend response.
    pairingAttemptsRemaining = registrationStatus.pairingAttemptsRemaining ?? 5;
    pairingBlockedUntil = registrationStatus.pairingBlockedUntil
        ? new Date(registrationStatus.pairingBlockedUntil).getTime()
        : 0;
    registrationRetryUntil = !registrationStatus.registered && registrationStatus.retryInSeconds > 0
        ? Date.now() + registrationStatus.retryInSeconds * 1000
        : 0;
    renderPairingLockout();

    // Map registration states to readable status messages.
    const stateMessages: Record<string, string> = {
        'not-configured': registrationStatus.coordinator
            ? 'Not started — click Start Coordinator'
            : 'Not connected — choose a coordinator',
        'pairing-required': pairingBlockedUntil > Date.now()
            ? 'Registration temporarily blocked'
            : pairingAttemptsRemaining < 5
                ? `Incorrect pairing code — ${pairingAttemptsRemaining} attempts remaining`
                : 'Pairing required — enter a new code and click Connect',
        'registering': 'Registering with the coordinator',
        'registered': 'Securely connected (mTLS)',
        'reconnecting': registrationStatus.retryInSeconds > 0
            ? `Coordinator unavailable — retrying in ${registrationStatus.retryInSeconds} seconds`
            : 'Coordinator unavailable — retrying',
        'revoked': 'Registration removed — pair this device again',
        'disconnected': 'Disconnected — registration data kept',
        'reconnect-failed': 'Reconnecting failed — coordinator unreachable'
    };
    const selectedRoleValue = document.querySelector<HTMLSelectElement>('#node-role-select')?.value ?? '';
    const roleSelected = selectedRoleValue === 'client' || selectedRoleValue === 'coordinator';
    const displayRole = !roleSelected && registrationStatus.state === 'not-configured'
        ? 'Not selected'
        : registrationStatus.coordinator
            ? 'Coordinator'
            : 'Client';
    // Choose the display message for the current registration state.
    const statusLabel = !roleSelected && registrationStatus.state === 'not-configured'
        ? 'Select a role to continue'
        : stateMessages[registrationStatus.state]
            ?? (registrationStatus.lastError ? friendlyConnectionError(registrationStatus.lastError) : 'Connecting');
    appendDetailRows(registrationContainer, [
        ['Role', displayRole],
        ['Device name', registrationStatus.deviceName || 'Unknown device'],
        ['Coordinator', registrationStatus.coordinator ? registrationStatus.coordinatorAddress || 'This device' : registrationStatus.coordinatorAddress || 'Not selected'],
        ['Status', statusLabel],
        ['Device ID', registrationStatus.deviceId || 'Not assigned']
    ]);

    // Find the area for retry hints and diagnostic details.
    const connectionHelpContainer = document.getElementById('connection-help');
    if (connectionHelpContainer) {
        connectionHelpContainer.replaceChildren();
        const showRetryHelp = !registrationStatus.registered
            && registrationStatus.configured
            && registrationStatus.state !== 'not-configured'
            && registrationStatus.state !== 'disconnected'
            && registrationStatus.state !== 'reconnect-failed'
            && Boolean(registrationStatus.lastError);
        if (showRetryHelp) {
            // Create the message that gives the registration retry countdown.
            const retryMessage = document.createElement('p');
            retryMessage.id = 'registration-retry-message';
            retryMessage.textContent = pairingBlockedUntil > Date.now()
                ? 'Registration is paused until the lockout timer reaches zero.'
                : registrationStatus.state === 'pairing-required' || registrationStatus.state === 'revoked'
                    ? 'Automatic registration is paused until a new pairing code is submitted.'
                    : registrationStatus.retryInSeconds > 0
                        ? `Registration will retry automatically in about ${registrationStatus.retryInSeconds} seconds.`
                        : 'Registration will retry automatically.';
            // Put raw registration details in a collapsible section.
            const technicalDetails = document.createElement('details');
            // Give the diagnostics disclosure a readable label.
            const summaryLabel = document.createElement('summary');
            summaryLabel.textContent = 'Technical details';
            // Preserve line breaks in the raw registration error.
            const technicalError = document.createElement('pre');
            technicalError.textContent = registrationStatus.lastError;
            technicalDetails.append(summaryLabel, technicalError);
            connectionHelpContainer.append(retryMessage, technicalDetails);
            renderRegistrationRetryCountdown();
        }
    }
}

// Check whether this window can call the Go backend.
const hasWailsGo = () => Boolean((window as { go?: unknown }).go);
// Check whether the native event and drag-and-drop hooks are available.
const hasWailsRuntime = () => Boolean((window as { runtime?: unknown }).runtime);

// Rabindra Neupane
// Fetches registration state and registered peers from Go and refreshes the UI.
async function refreshRegistration() {
    // Show a standalone preview when Wails bindings are unavailable.
    if (!hasWailsGo()) {
        localRegistrationIsReady = false;
        // Show the desktop-launch hint in the registration area.
        const registrationStatusLabel = document.getElementById('registration-status');
        if (registrationStatusLabel) registrationStatusLabel.textContent = 'Run via FileSync.exe or wails dev to connect to coordinator.';
        // Find the sidebar name to label the browser preview.
        const sidebarDeviceName = document.getElementById('sidebar-device-name');
        // Find the sidebar address to show that the preview is offline.
        const sidebarDeviceAddress = document.getElementById('sidebar-device-address');
        if (sidebarDeviceName) sidebarDeviceName.textContent = 'Local Preview';
        if (sidebarDeviceAddress) sidebarDeviceAddress.textContent = 'Offline mode';
        // Find the connection warning to show in preview mode.
        const connectionBanner = document.getElementById('connection-banner');
        if (connectionBanner) connectionBanner.hidden = false;
        // Find the empty illustration for the simulated file workspace.
        const emptyStateContainer = document.getElementById('file-empty-state');
        // Find the file table viewport used in preview mode.
        const fileTableScroll = document.getElementById('file-table-scroll');
        if (fileTableScroll) fileTableScroll.hidden = true;
        if (emptyStateContainer) emptyStateContainer.hidden = false;
        // Find the file list status to explain preview limitations.
        const fileListStatus = document.getElementById('file-list-status');
        if (fileListStatus) fileListStatus.textContent = '0 files in Synced Files';
        renderPeerPicker([]);
        updateTransferActionAvailability();
        return;
    }
    if (registrationRefreshRunning) return;
    registrationRefreshRunning = true;
    // Find where to display the latest registration result.
    const registrationStatusLabel = document.getElementById('registration-status');
    try {
        // Read the device role, identity, and registration from Go.
        const registrationStatus = await GetRegistrationStatus();
        ownDeviceID = registrationStatus.deviceId;
        ownDeviceName = registrationStatus.deviceName;
        ownDeviceAddress = registrationStatus.localAddress;
        ownDeviceIsCoordinator = registrationStatus.coordinator;
        localRegistrationIsReady = registrationStatus.registered;
        latestRegistrationState = registrationStatus.state || 'not-configured';
        latestCoordinatorAddress = registrationStatus.coordinatorAddress || '';
        latestDiscoverable = (registrationStatus as { discoverable?: boolean }).discoverable ?? true;

        // Log registration only when its meaningful state changes, not on every five-second refresh.
        const registrationStateKey = [
            registrationStatus.coordinator ? 'coordinator' : 'client',
            registrationStatus.configured ? 'configured' : 'not-configured',
            registrationStatus.registered ? 'registered' : 'not-registered',
            registrationStatus.state || '',
        ].join(':');
        if (registrationStateKey !== lastLoggedRegistrationState) {
            lastLoggedRegistrationState = registrationStateKey;
            // Convert the registration role flag into a visible label.
            const roleName = registrationStatus.coordinator ? 'Coordinator' : 'Client';
            if (registrationStatus.registered) {
                appendSystemLog('info', `${roleName} registration is active and authenticated`);
            } else if (registrationStatus.configured) {
                appendSystemLog('warn', `${roleName} registration is configured but not connected`);
            } else {
                appendSystemLog('info', `${roleName} role selected; registration is not configured`);
            }
        }

        // Find where the local device name is shown in the sidebar.
        const sidebarDeviceName = document.getElementById('sidebar-device-name');
        // Find where the device's LAN address is shown in the sidebar.
        const sidebarDeviceAddress = document.getElementById('sidebar-device-address');
        // Find the sidebar badge that displays the current role.
        const sidebarRoleBadge = document.getElementById('sidebar-role');
        // Find the navigation indicator to update connection styling.
        const connectionDot = document.getElementById('connection-tab-status');
        if (sidebarDeviceName) sidebarDeviceName.textContent = registrationStatus.deviceName || 'This device';
        if (sidebarDeviceAddress) sidebarDeviceAddress.textContent = registrationStatus.localAddress || 'Address unavailable';
        if (sidebarRoleBadge) sidebarRoleBadge.textContent = registrationStatus.coordinator ? 'Coordinator' : 'Client';
        if (connectionDot) {
            connectionDot.classList.toggle('status-online', registrationStatus.registered);
            connectionDot.classList.toggle('status-attention', !registrationStatus.registered && registrationStatus.configured);
        }

        const roleSelect = document.querySelector<HTMLSelectElement>('#node-role-select');
        // Find the address field used for the client role.
        const coordinatorAddressInput = document.querySelector<HTMLInputElement>('#coordinator-address');
        if (!registrationSettingsLoaded && !registrationSettingsEdited && roleSelect && coordinatorAddressInput) {
            const hasSavedOrActiveRole = registrationStatus.coordinator
                || registrationStatus.configured
                || registrationStatus.registered
                || (registrationStatus.state && registrationStatus.state !== 'not-configured');
            roleSelect.value = hasSavedOrActiveRole
                ? (registrationStatus.coordinator ? 'coordinator' : 'client')
                : '';
            coordinatorAddressInput.value = '';
            coordinatorAddressInput.disabled = registrationStatus.coordinator;
        }
        // Keep the pending role visible while the user edits connection settings.
        const selectedRoleValue = roleSelect?.value || '';
        const displayedCoordinatorMode = registrationSettingsEdited
            ? (selectedRoleValue === 'coordinator')
            : (selectedRoleValue === 'coordinator' || registrationStatus.coordinator);
        updateCoordinatorSecurityControls(displayedCoordinatorMode);
        registrationSettingsLoaded = true;
        if (registrationStatusLabel) {
            renderRegistrationStatus(registrationStatusLabel, registrationStatus);
            showPendingRole(displayedCoordinatorMode);
        }
        if ((!registrationStatus.configured || !registrationStatus.registered) && !showingDiscovery) renderDevices([]);
        if (registrationStatus.configured && registrationStatus.registered && !showingDiscovery) {
            // Load the peers registered with the coordinator.
            const registeredDevices = await GetRegisteredDevices();
            if (!showingDiscovery) renderDevices(registeredDevices);
        }
        if (registrationStatus.registered && !registrationStatus.coordinator) {
            // Find the entry field so the used pairing code can be cleared.
            const pairingCodeField = document.querySelector<HTMLInputElement>('#pairing-code');
            if (pairingCodeField) pairingCodeField.value = '';
        }
        if (registrationStatus.coordinator) await refreshPairingStatus();
    } catch (registrationError) {
        localRegistrationIsReady = false;
        // Convert the registration failure to a message a user can act on.
        const registrationErrorMessage = friendlyConnectionError(registrationError);
        // Build a stable error key to recognize repeated failures.
        const registrationErrorKey = `error:${registrationErrorMessage}`;
        if (registrationErrorKey !== lastLoggedRegistrationState) {
            lastLoggedRegistrationState = registrationErrorKey;
            appendSystemLog('error', `Registration: ${registrationErrorMessage}`);
        }
        if (registrationStatusLabel) registrationStatusLabel.textContent = registrationErrorMessage;
        showConnectionHelp(registrationError);
        if (!showingDiscovery) {
            selectedDeviceAddress = null;
            // Find the registered peer list to update after the failure.
            const devicesContainer = document.getElementById('connected-devices');
            if (devicesContainer) {
                devicesContainer.textContent = isLocalRegistrationError(registrationError)
                    ? 'Registered devices are unavailable because local registration failed to start.'
                    : 'Coordinator unavailable. Registration will retry automatically.';
                observeRegisteredDeviceList();
            }
        }
        updateTransferActionAvailability();
    } finally {
        registrationRefreshRunning = false;
        updateTransferActionAvailability();
    }
}

// Role selector dropdown in Connections.
const nodeRoleSelect = document.querySelector<HTMLSelectElement>('#node-role-select');
const isCoordinatorRoleSelected = () => nodeRoleSelect?.value === 'coordinator';
// Find the address input used to connect to a coordinator.
const coordinatorAddressInput = document.querySelector<HTMLInputElement>('#coordinator-address');
// Find the field where clients enter the pairing code.
const pairingCodeInput = document.querySelector<HTMLInputElement>('#pairing-code');
// Find the coordinator-only button that opens the pairing window.
const startPairingButton = document.querySelector<HTMLButtonElement>('#start-pairing-button');
// Find the shared Start or Connect action.
const saveCoordinatorButton = document.querySelector<HTMLButtonElement>('#save-coordinator-button');

// Rabindra Neupane
// Disables pairing inputs and shows a countdown while client pairing is locked out.
function renderPairingLockout() {
    // Find the banner that shows when pairing can be tried again.
    const lockoutBanner = document.getElementById('pairing-lockout');
    // Apply client lockout rules only while the Client role is selected.
    const clientSelected = !isCoordinatorRoleSelected();
    // Compute the lockout from its deadline so ticks cannot drift.
    const remainingSeconds = Math.max(0, Math.ceil((pairingBlockedUntil - Date.now()) / 1000));
    // Keep pairing disabled while a client lockout is still active.
    const pairingBlocked = clientSelected && remainingSeconds > 0;
    if (!lockoutBanner) return;

    if (pairingCodeInput) pairingCodeInput.disabled = pairingBlocked;
    if (saveCoordinatorButton) saveCoordinatorButton.disabled = pairingBlocked;
    lockoutBanner.hidden = !pairingBlocked;

    if (pairingBlocked) {
        // Convert the lockout deadline to whole minutes.
        const remainingMinutes = Math.floor(remainingSeconds / 60);
        // Pad the remaining seconds for a stable countdown label.
        const formattedSeconds = String(remainingSeconds % 60).padStart(2, '0');
        lockoutBanner.replaceChildren();
        // Create the heading that explains the temporary pairing lock.
        const lockoutHeading = document.createElement('strong');
        lockoutHeading.textContent = 'Too many incorrect pairing attempts.';
        // Create the live countdown text beside the heading.
        const countdownSpan = document.createElement('span');
        countdownSpan.textContent = ` Try again in ${remainingMinutes}:${formattedSeconds}`;
        lockoutBanner.append(lockoutHeading, countdownSpan);
        return;
    }

    if (pairingBlockedUntil > 0 && remainingSeconds === 0) pairingBlockedUntil = 0;
    lockoutBanner.replaceChildren();
}

// Rabindra Neupane
// Updates the automatic registration retry countdown once per second.
function renderRegistrationRetryCountdown() {
    // Find the retry message to update on each timer tick.
    const retryMessageElement = document.getElementById('registration-retry-message');
    // Keep the retry timer quiet while the pairing lockout is active.
    if (!retryMessageElement || pairingBlockedUntil > Date.now() || registrationRetryUntil <= 0) return;
    // Calculate the time remaining without letting it fall below zero.
    const remainingSeconds = Math.max(0, Math.ceil((registrationRetryUntil - Date.now()) / 1000));
    retryMessageElement.textContent = remainingSeconds > 0
        ? `Registration will retry automatically in ${remainingSeconds} ${remainingSeconds === 1 ? 'second' : 'seconds'}.`
        : 'Registration retrying now...';
}

// Rabindra Neupane
// Shows raw connection error details inside a collapsible panel.
function showConnectionHelp(connectionError: unknown) {
    // Find where connection errors can display technical details.
    const connectionHelpContainer = document.getElementById('connection-help');
    if (!connectionHelpContainer) return;
    connectionHelpContainer.replaceChildren();
    // Create an expandable section for the full error.
    const technicalDetails = document.createElement('details');
    // Create the label that opens the technical details.
    const summaryLabel = document.createElement('summary');
    summaryLabel.textContent = 'Technical details';
    // Preserve formatting in the backend error text.
    const technicalError = document.createElement('pre');
    technicalError.textContent = String(connectionError ?? 'No additional details.');
    technicalDetails.append(summaryLabel, technicalError);
    connectionHelpContainer.append(technicalDetails);
}

// Rabindra Neupane
// Previews the selected device role in the status card before changes are saved.
function showPendingRole(isCoordinator: boolean) {
    const selectedRoleValue = nodeRoleSelect?.value ?? '';
    const registrationStatusContainer = document.getElementById('registration-status');
    if (!selectedRoleValue && !ownDeviceIsCoordinator && !localRegistrationIsReady) {
        if (registrationStatusContainer) {
            appendDetailRows(registrationStatusContainer, [
                ['Role', 'Not selected'],
                ['Device name', ownDeviceName || 'Unknown device'],
                ['Coordinator', 'Not selected'],
                ['Status', 'Select a role to continue'],
                ['Device ID', ownDeviceID || 'Not assigned']
            ]);
        }
        return;
    }
    if (!registrationSettingsEdited) return;
    if (!registrationStatusContainer) return;

    // Convert the selected role to its readable name.
    const selectedRole = isCoordinator ? 'Coordinator' : 'Client';
    // Explain what still needs to happen for the selected role.
    const pendingStatus = isCoordinator
        ? 'Not started — click Start Coordinator'
        : 'Not connected — enter the pairing code and click Connect';
    appendDetailRows(registrationStatusContainer, [
        ['Role', selectedRole],
        ['Device name', ownDeviceName || 'Unknown device'],
        ['Coordinator', isCoordinator ? (ownDeviceAddress || 'Not started') : (coordinatorAddressInput?.value.trim() || 'Not selected')],
        ['Status', pendingStatus],
        ['Device ID', ownDeviceID || 'Not assigned']
    ]);
}

// Rabindra Neupane
// Toggles client vs coordinator controls whenever the user switches node role.
function updateCoordinatorSecurityControls(isCoordinator: boolean) {
    // Find the controls for connecting to another coordinator.
    const selectedRole = nodeRoleSelect?.value ?? '';
    const roleChosen = selectedRole === 'client' || selectedRole === 'coordinator';
    const clientControls = document.getElementById('client-connection-controls');
    const clientPairingFields = document.getElementById('client-pairing-fields');
    const toggleManualButton = document.getElementById('toggle-manual-coordinator-button');
    const returnToFindButton = document.getElementById('change-coordinator-button');
    const clientConnectedPanel = document.getElementById('client-connected-panel');
    const clientConnectedTitle = document.getElementById('client-connected-title');
    const clientConnectedSubtitle = document.getElementById('client-connected-subtitle');
    const clientConnectedDetails = document.getElementById('client-connected-details');
    const disconnectButton = document.querySelector<HTMLButtonElement>('#disconnect-coordinator-button');
    const reconnectButton = document.querySelector<HTMLButtonElement>('#reconnect-coordinator-button');
    const coordinatorStartCard = document.getElementById('coordinator-start-card');
    // Find the controls for pairing clients with this coordinator.
    const coordinatorControls = document.getElementById('coordinator-pairing-controls');
    // Show pairing controls only when the coordinator role is already running.
    const coordinatorStarted = roleChosen && isCoordinator && ownDeviceIsCoordinator && !registrationSettingsEdited;
    const clientHasSavedIdentity = Boolean(ownDeviceID) && Boolean(latestCoordinatorAddress);
    const clientConnectedView = roleChosen && !isCoordinator && !registrationSettingsEdited && (
        latestRegistrationState === 'registered'
        || latestRegistrationState === 'disconnected'
        || (clientHasSavedIdentity && (
            latestRegistrationState === 'registering'
            || latestRegistrationState === 'reconnecting'
            || latestRegistrationState === 'reconnect-failed'
        ))
    );
    const showPairingFields = roleChosen && !isCoordinator && !clientConnectedView && (
        clientPairingFieldsOpen
        || Boolean(coordinatorAddressInput?.value.trim())
        || ['pairing-required', 'registering', 'reconnecting'].includes(latestRegistrationState)
    );

    const setupColumn = document.querySelector<HTMLElement>('.setup-column');
    const connectionSummary = document.querySelector<HTMLElement>('.connection-summary');
    const registeredDevicesSection = document.querySelector<HTMLElement>('.registered-devices-section');
    if (setupColumn) setupColumn.hidden = !roleChosen;
    if (connectionSummary) connectionSummary.hidden = !roleChosen;
    if (registeredDevicesSection) registeredDevicesSection.hidden = !roleChosen;
    if (clientControls) clientControls.hidden = !roleChosen || isCoordinator || clientConnectedView;
    const findCoordinatorButton = document.getElementById('find-coordinator-button');
    const coordinatorSearchResults = document.getElementById('coordinator-search-results');
    if (findCoordinatorButton) findCoordinatorButton.hidden = showPairingFields;
    if (coordinatorSearchResults) coordinatorSearchResults.hidden = showPairingFields;
    if (clientPairingFields) clientPairingFields.hidden = !showPairingFields;
    if (toggleManualButton) toggleManualButton.hidden = showPairingFields;
    if (returnToFindButton) returnToFindButton.hidden = !showPairingFields;
    if (clientConnectedPanel) clientConnectedPanel.hidden = !clientConnectedView;
    if (coordinatorStartCard) coordinatorStartCard.hidden = !roleChosen || !isCoordinator || coordinatorStarted;
    if (coordinatorControls) coordinatorControls.hidden = !coordinatorStarted;
    const startAddrPreview = document.getElementById('coordinator-address-preview');
    if (startAddrPreview) startAddrPreview.textContent = ownDeviceAddress || 'Detecting...';
    const customNameInput = document.querySelector<HTMLInputElement>('#coordinator-custom-name');
    if (customNameInput && document.activeElement !== customNameInput && !customNameInput.dataset.userEdited) {
        customNameInput.value = ownDeviceName || '';
    }
    const startDiscoverable = document.querySelector<HTMLInputElement>('#coordinator-discoverable');
    if (startDiscoverable && !startDiscoverable.dataset.userEdited) startDiscoverable.checked = latestDiscoverable;
    const clientLockedToCoordinator = !ownDeviceIsCoordinator && (localRegistrationIsReady || latestRegistrationState === 'registered');
    const coordinatorLockedToSession = ownDeviceIsCoordinator;
    const roleLocked = clientLockedToCoordinator || coordinatorLockedToSession;
    if (nodeRoleSelect) {
        nodeRoleSelect.value = roleChosen ? (isCoordinator ? 'coordinator' : 'client') : '';
        nodeRoleSelect.disabled = roleLocked;
        const coordOpt = nodeRoleSelect.querySelector<HTMLOptionElement>('option[value="coordinator"]');
        if (coordOpt) coordOpt.disabled = clientLockedToCoordinator;
        nodeRoleSelect.title = clientLockedToCoordinator
            ? 'Disconnect or Forget your current coordinator before switching to Coordinator mode.'
            : coordinatorLockedToSession
                ? 'End Coordinator Session before switching roles.'
                : '';
    }
    const roleHint = document.getElementById('node-role-hint');
    if (roleHint) {
        roleHint.textContent = !roleChosen
            ? 'Choose Client to pair with a coordinator, or Coordinator to host a sync group.'
            : clientLockedToCoordinator
                ? 'Disconnect or Forget your current coordinator before switching to Coordinator.'
                : coordinatorLockedToSession
                    ? 'End Coordinator Session before switching to Client or changing role.'
                    : isCoordinator
                        ? 'Manages device registry, pairing window, and chunk inventory.'
                        : 'Pairs with a coordinator using mutual TLS certificates.';
    }
    const roleBar = document.getElementById('role-selector-bar');
    if (roleBar) {
        roleBar.classList.toggle('is-coordinator', roleChosen && isCoordinator);
        roleBar.classList.toggle('is-client', roleChosen && !isCoordinator);
        roleBar.classList.toggle('is-locked', roleLocked);
    }
    const roleBadge = document.getElementById('node-role-badge');
    if (roleBadge) {
        roleBadge.classList.toggle('is-coordinator', roleChosen && isCoordinator);
        roleBadge.classList.toggle('is-client', roleChosen && !isCoordinator);
        roleBadge.textContent = !roleChosen
            ? 'Select a role'
            : clientLockedToCoordinator
                ? 'Client · Locked'
                : coordinatorLockedToSession
                    ? 'Coordinator · Locked'
                    : isCoordinator
                        ? 'Coordinator'
                        : 'Client';
    }
    if (coordinatorAddressInput) coordinatorAddressInput.disabled = isCoordinator;

    if (clientConnectedView) {
        const isDisconnected = latestRegistrationState === 'disconnected';
        const isReconnectFailed = latestRegistrationState === 'reconnect-failed';
        const isReconnecting = latestRegistrationState === 'registering' || latestRegistrationState === 'reconnecting';
        if (clientConnectedTitle) {
            clientConnectedTitle.textContent = isDisconnected
                ? 'Disconnected from coordinator'
                : isReconnectFailed
                    ? 'Reconnecting failed'
                    : isReconnecting
                        ? 'Reconnecting to coordinator...'
                        : 'Connected to coordinator';
        }
        if (clientConnectedSubtitle) {
            clientConnectedSubtitle.textContent = isDisconnected
                ? 'Connection is paused. Saved registration data is intact so you can reconnect anytime.'
                : isReconnectFailed
                    ? 'Could not reach the coordinator after 3 attempts. Click Reconnect to try again.'
                    : isReconnecting
                        ? 'Connecting with your saved mTLS registration...'
                        : 'This device is paired with mTLS and ready to sync.';
        }
        if (clientConnectedDetails) {
            appendDetailRows(clientConnectedDetails, [
                ['Coordinator', latestCoordinatorAddress || 'Unknown'],
                ['Device ID', ownDeviceID || 'Assigned'],
                ['Status', isDisconnected ? 'Disconnected (saved)' : isReconnectFailed ? 'Reconnecting failed' : isReconnecting ? 'Reconnecting...' : 'Connected (mTLS)'],
            ]);
        }
        if (disconnectButton) {
            disconnectButton.hidden = isDisconnected || isReconnectFailed;
            disconnectButton.disabled = isReconnecting;
        }
        if (reconnectButton) {
            reconnectButton.hidden = !(isDisconnected || isReconnectFailed);
            reconnectButton.disabled = isReconnecting;
        }
    }

    if (saveCoordinatorButton) {
        saveCoordinatorButton.textContent = isCoordinator ? 'Start Coordinator' : 'Connect';
        saveCoordinatorButton.hidden = isCoordinator ? (!roleChosen || coordinatorStarted) : (!roleChosen || !showPairingFields || clientConnectedView);
        if (isCoordinator && coordinatorStartCard && saveCoordinatorButton.parentElement !== coordinatorStartCard) {
            coordinatorStartCard.append(saveCoordinatorButton);
        } else if (!isCoordinator) {
            const pairingActions = document.querySelector('.client-pairing-actions');
            if (pairingActions && saveCoordinatorButton.parentElement !== pairingActions) {
                pairingActions.prepend(saveCoordinatorButton);
            }
        }
    }
    showPendingRole(isCoordinator);
}

// Rabindra Neupane
// Updates the coordinator pairing window countdown every second.
function renderPairingCountdown() {
    // Find the spot used to show the current pairing code.
    const pairingCodeDisplay = document.getElementById('pairing-code-display');
    // Find the label that displays when the code expires.
    const pairingCountdown = document.getElementById('pairing-countdown');
    const stopPairingButton = document.querySelector<HTMLButtonElement>('#stop-pairing-button');
    if (!pairingCodeDisplay || !pairingCountdown || !activePairingCode || pairingExpiresAt <= 0) {
        if (stopPairingButton) {
            stopPairingButton.classList.add('is-hidden-slot');
            stopPairingButton.disabled = true;
        }
        return;
    }

    // Calculate the remaining pairing time from the actual deadline.
    const remainingSeconds = Math.max(0, Math.ceil((pairingExpiresAt - Date.now()) / 1000));
    // Clear expired codes so they cannot be copied from the card.
    if (remainingSeconds === 0) {
        pairingCodeDisplay.textContent = 'Pairing closed';
        pairingCountdown.textContent = 'Code expired. Create another code when the client is ready.';
        activePairingCode = '';
        pairingExpiresAt = 0;
        if (stopPairingButton) {
            stopPairingButton.classList.add('is-hidden-slot');
            stopPairingButton.disabled = true;
        }
        return;
    }
    if (stopPairingButton) {
        stopPairingButton.classList.remove('is-hidden-slot');
        stopPairingButton.disabled = false;
    }
    // Break the remaining pairing time into full minutes.
    const remainingMinutes = Math.floor(remainingSeconds / 60);
    // Pad seconds so the pairing countdown stays easy to scan.
    const formattedSeconds = String(remainingSeconds % 60).padStart(2, '0');
    pairingCodeDisplay.textContent = activePairingCode.replace(/(\d{3})(\d{3})/, '$1 $2');
    pairingCountdown.textContent = `${remainingMinutes}:${formattedSeconds} remaining`;
}

// Rabindra Neupane
// Reads the active coordinator pairing code and expiration time from Go.
async function refreshPairingStatus() {
    // Find where to display the current coordinator pairing state.
    const pairingCodeDisplay = document.getElementById('pairing-code-display');
    // Find the timer text that accompanies the pairing code.
    const pairingCountdown = document.getElementById('pairing-countdown');
    if (!pairingCodeDisplay || !pairingCountdown) return;
    const stopPairingButton = document.querySelector<HTMLButtonElement>('#stop-pairing-button');
    try {
        // Ask the coordinator service whether its pairing window is open.
        const pairingStatus = await GetCoordinatorPairingStatus();
        if (!pairingStatus.active) {
            activePairingCode = '';
            pairingExpiresAt = 0;
            pairingCodeDisplay.textContent = 'Pairing closed';
            pairingCountdown.textContent = 'Create a code when the client is ready.';
            if (stopPairingButton) {
                stopPairingButton.classList.add('is-hidden-slot');
                stopPairingButton.disabled = true;
            }
            return;
        }
        activePairingCode = pairingStatus.code ?? '';
        pairingExpiresAt = pairingStatus.expiresAt ? new Date(pairingStatus.expiresAt).getTime() : 0;
        renderPairingCountdown();
    } catch (pairingStatusError) {
        if (stopPairingButton) {
            stopPairingButton.classList.add('is-hidden-slot');
            stopPairingButton.disabled = true;
        }
        pairingCodeDisplay.textContent = 'Pairing unavailable';
        pairingCountdown.textContent = friendlyConnectionError(pairingStatusError);
    }
}

// Stops coordinator-only services as soon as the user intentionally selects Client.
async function switchToClientMode() {
    // Keep the role controls stable while the backend saves the new client state.
    if (saveCoordinatorButton) saveCoordinatorButton.disabled = true;
    try {
        // Switch to Client mode while preserving any saved client pairing credentials.
        await SwitchToClientMode();
        registrationSettingsEdited = false;
        showingDiscovery = false;
        if (pairingCodeInput) pairingCodeInput.value = '';
        // Reload Local Node and role details from the backend's confirmed state.
        await refreshRegistration();
    } catch (roleChangeError) {
        if (nodeRoleSelect) nodeRoleSelect.value = 'coordinator';
        updateCoordinatorSecurityControls(true);
        // Find the status card for feedback about the saved role.
        const registrationStatusLabel = document.getElementById('registration-status');
        if (registrationStatusLabel) registrationStatusLabel.textContent = friendlyConnectionError(roleChangeError);
        showConnectionHelp(roleChangeError);
    } finally {
        // Re-enable the action after the saved role is reflected in the interface.
        if (saveCoordinatorButton) saveCoordinatorButton.disabled = false;
    }
}

nodeRoleSelect?.addEventListener('change', () => {
    const selected = nodeRoleSelect.value;
    if (ownDeviceIsCoordinator && selected !== 'coordinator') {
        nodeRoleSelect.value = 'coordinator';
        return;
    }
    if (!selected) {
        registrationSettingsEdited = false;
        updateCoordinatorSecurityControls(false);
        void refreshRegistration();
        return;
    }
    const wantsCoordinator = selected === 'coordinator';
    if (wantsCoordinator && !ownDeviceIsCoordinator && (localRegistrationIsReady || latestRegistrationState === 'registered')) {
        nodeRoleSelect.value = 'client';
        return;
    }
    registrationSettingsEdited = true;
    if (!wantsCoordinator && coordinatorAddressInput) coordinatorAddressInput.value = '';
    updateCoordinatorSecurityControls(wantsCoordinator);
    if (!wantsCoordinator) void switchToClientMode();
});
coordinatorAddressInput?.addEventListener('input', () => {
    registrationSettingsEdited = true;
    showPendingRole(false);
});
pairingCodeInput?.addEventListener('input', () => {
    pairingCodeInput.value = pairingCodeInput.value.replace(/\D/g, '').slice(0, 6);
    registrationSettingsEdited = true;
});
pairingCodeInput?.addEventListener('keydown', event => {
    if (event.key === 'Enter' && saveCoordinatorButton && !saveCoordinatorButton.disabled && !saveCoordinatorButton.hidden) {
        event.preventDefault();
        saveCoordinatorButton.click();
    }
});
document.getElementById('toggle-manual-coordinator-button')?.addEventListener('click', () => {
    showingDiscovery = false;
    coordinatorSearchRunning = false;
    const resultsEl = document.getElementById('coordinator-search-results');
    if (resultsEl) resultsEl.replaceChildren();
    const findBtn = document.querySelector<HTMLButtonElement>('#find-coordinator-button');
    if (findBtn) findBtn.disabled = false;
    clientPairingFieldsOpen = true;
    updateCoordinatorSecurityControls(false);
    coordinatorAddressInput?.focus();
});
document.getElementById('change-coordinator-button')?.addEventListener('click', () => {
    clientPairingFieldsOpen = false;
    if (coordinatorAddressInput) coordinatorAddressInput.value = '';
    if (pairingCodeInput) pairingCodeInput.value = '';
    registrationSettingsEdited = false;
    updateCoordinatorSecurityControls(false);
});
document.getElementById('disconnect-coordinator-button')?.addEventListener('click', async () => {
    const btn = document.querySelector<HTMLButtonElement>('#disconnect-coordinator-button');
    if (btn) btn.disabled = true;
    try {
        await DisconnectFromCoordinator();
        registrationSettingsEdited = false;
        await refreshRegistration();
    } catch (disconnectError) {
        showConnectionHelp(disconnectError);
    } finally {
        if (btn) btn.disabled = latestRegistrationState === 'registering' || latestRegistrationState === 'reconnecting';
    }
});
document.getElementById('reconnect-coordinator-button')?.addEventListener('click', async () => {
    const btn = document.querySelector<HTMLButtonElement>('#reconnect-coordinator-button');
    if (btn) btn.disabled = true;
    try {
        await ReconnectToCoordinator();
        registrationSettingsEdited = false;
        await refreshRegistration();
    } catch (reconnectError) {
        showConnectionHelp(reconnectError);
    } finally {
        if (btn) btn.disabled = false;
    }
});
document.getElementById('connected-change-coordinator-button')?.addEventListener('click', async () => {
    const confirmed = await showConfirmDialog({
        title: 'Switch Coordinator?',
        message: 'Clear your current coordinator pairing so you can choose a new one?',
        confirmLabel: 'Switch',
        variant: 'danger',
    });
    if (!confirmed) return;
    const btn = document.querySelector<HTMLButtonElement>('#connected-change-coordinator-button');
    if (btn) btn.disabled = true;
    try {
        await ForgetCoordinatorRegistration();
        clientPairingFieldsOpen = false;
        registrationSettingsEdited = false;
        if (coordinatorAddressInput) coordinatorAddressInput.value = '';
        if (pairingCodeInput) pairingCodeInput.value = '';
        await refreshRegistration();
    } catch (changeError) {
        showConnectionHelp(changeError);
    } finally {
        if (btn) btn.disabled = latestRegistrationState === 'registering' || latestRegistrationState === 'reconnecting';
    }
});
document.getElementById('forget-registration-button')?.addEventListener('click', async () => {
    const confirmed = await showConfirmDialog({
        title: 'Forget Registration Data?',
        message: 'Delete saved coordinator registration and certificates? You will need a new pairing code to reconnect.',
        confirmLabel: 'Forget',
        variant: 'danger',
    });
    if (!confirmed) return;
    const btn = document.querySelector<HTMLButtonElement>('#forget-registration-button');
    if (btn) btn.disabled = true;
    try {
        await ForgetCoordinatorRegistration();
        clientPairingFieldsOpen = false;
        registrationSettingsEdited = false;
        if (coordinatorAddressInput) coordinatorAddressInput.value = '';
        if (pairingCodeInput) pairingCodeInput.value = '';
        await refreshRegistration();
    } catch (forgetError) {
        showConnectionHelp(forgetError);
    } finally {
        if (btn) btn.disabled = latestRegistrationState === 'registering' || latestRegistrationState === 'reconnecting';
    }
});
document.getElementById('stop-pairing-button')?.addEventListener('click', async () => {
    const stopBtn = document.querySelector<HTMLButtonElement>('#stop-pairing-button');
    if (stopBtn) stopBtn.disabled = true;
    try {
        await StopCoordinatorPairing();
        await refreshPairingStatus();
    } catch (stopError) {
        showConnectionHelp(stopError);
    } finally {
        if (stopBtn) stopBtn.disabled = false;
    }
});
document.getElementById('stop-coordinator-button')?.addEventListener('click', async () => {
    const confirmed = await showConfirmDialog({
        title: 'End Coordinator Session?',
        message: 'Connected clients will go offline until you start the coordinator again.',
        confirmLabel: 'End Session',
        variant: 'danger',
    });
    if (!confirmed) return;
    const stopCoordBtn = document.querySelector<HTMLButtonElement>('#stop-coordinator-button');
    if (stopCoordBtn) stopCoordBtn.disabled = true;
    try {
        await StopCoordinatorRegistry();
        registrationSettingsEdited = false;
        if (nodeRoleSelect) nodeRoleSelect.value = 'coordinator';
        await refreshRegistration();
    } catch (stopError) {
        showConnectionHelp(stopError);
    } finally {
        if (stopCoordBtn) stopCoordBtn.disabled = false;
    }
});
document.getElementById('copy-coordinator-address-button')?.addEventListener('click', async event => {
    const button = event.currentTarget as HTMLButtonElement | null;
    if (!ownDeviceAddress || !navigator.clipboard) return;
    try {
        await navigator.clipboard.writeText(ownDeviceAddress);
        if (button) {
            const orig = button.textContent;
            button.textContent = 'Copied!';
            window.setTimeout(() => { button.textContent = orig; }, 1400);
        }
    } catch {
        // Ignore clipboard errors when unavailable.
    }
});
document.getElementById('coordinator-custom-name')?.addEventListener('input', e => {
    (e.currentTarget as HTMLInputElement).dataset.userEdited = '1';
});
document.getElementById('coordinator-discoverable')?.addEventListener('change', e => {
    (e.currentTarget as HTMLInputElement).dataset.userEdited = '1';
});

saveCoordinatorButton?.addEventListener('click', async () => {
    saveCoordinatorButton.disabled = true;
    try {
        const wantsCoordinator = isCoordinatorRoleSelected();
        if (wantsCoordinator) {
            const customNameEl = document.querySelector<HTMLInputElement>('#coordinator-custom-name');
            const discoverableEl = document.querySelector<HTMLInputElement>('#coordinator-discoverable');
            await SetCoordinatorOptions(
                customNameEl?.value ?? '',
                discoverableEl?.checked ?? true,
                2,
            );
            if (customNameEl) delete customNameEl.dataset.userEdited;
            if (discoverableEl) delete discoverableEl.dataset.userEdited;
        }
        await ConfigureCoordinatorConnection(wantsCoordinator, coordinatorAddressInput?.value ?? '', pairingCodeInput?.value ?? '');
        if (wantsCoordinator && document.querySelector<HTMLInputElement>('#coordinator-auto-pair')?.checked) {
            await StartCoordinatorPairing().catch(() => undefined);
        }
        registrationSettingsEdited = false;
        showingDiscovery = false;
        // Find old discovery results to clear after the connection changes.
        const searchResultsContainer = document.getElementById('coordinator-search-results');
        if (searchResultsContainer) searchResultsContainer.replaceChildren();
        await refreshRegistration();
    } catch (configurationError) {
        // Find the status card to report a failed configuration.
        const registrationStatusLabel = document.getElementById('registration-status');
        if (registrationStatusLabel) registrationStatusLabel.textContent = friendlyConnectionError(configurationError);
        showConnectionHelp(configurationError);
    } finally {
        saveCoordinatorButton.disabled = false;
        renderPairingLockout();
    }
});

startPairingButton?.addEventListener('click', async () => {
    // Save the pairing button's label so it can be restored after the request.
    const originalButtonLabel = startPairingButton.textContent;
    startPairingButton.disabled = true;
    startPairingButton.textContent = 'Creating code...';
    try {
        await StartCoordinatorPairing();
        await refreshPairingStatus();
    } catch (pairingStartError) {
        // Find where to report a pairing start failure.
        const pairingCodeDisplay = document.getElementById('pairing-code-display');
        // Find the timer label to show pairing feedback.
        const pairingCountdown = document.getElementById('pairing-countdown');
        if (pairingCodeDisplay) pairingCodeDisplay.textContent = 'Cannot create code';
        if (pairingCountdown) pairingCountdown.textContent = friendlyConnectionError(pairingStartError);
    } finally {
        startPairingButton.disabled = false;
        startPairingButton.textContent = originalButtonLabel;
    }
});

document.getElementById('registered-devices-button')?.addEventListener('click', async () => {
    // Find the refresh action in the registered devices section.
    const refreshButton = document.querySelector<HTMLButtonElement>('#registered-devices-button');
    // Find the label that changes while the device list refreshes.
    const refreshLabel = refreshButton?.querySelector<HTMLElement>('.refresh-label');
    // Find the registered peer list to redraw with the new results.
    const devicesContainer = document.getElementById('connected-devices');
    // Find where device refresh progress and errors are announced.
    const refreshStatusElement = document.getElementById('registered-devices-status');
    if (refreshButton) {
        refreshButton.disabled = true;
        refreshButton.classList.add('is-refreshing');
    }
    if (refreshLabel) refreshLabel.textContent = 'Refreshing...';
    if (refreshStatusElement) refreshStatusElement.textContent = '· Checking coordinator...';
    devicesContainer?.classList.add('is-refreshing');

    showingDiscovery = false;
    // Clear discovery output so this view shows registered peer results.
    const searchResultsContainer = document.getElementById('coordinator-search-results');
    if (searchResultsContainer) searchResultsContainer.replaceChildren();

    // Record the start time to keep refresh feedback visible long enough to notice.
    const refreshStartedAt = Date.now();
    try {
        if (hasWailsGo()) {
            // Check registration before asking for the coordinator's peer list.
            const registrationStatus = await GetRegistrationStatus();
            // Refresh the local registration details alongside the peer list.
            const registrationStatusLabel = document.getElementById('registration-status');
            if (registrationStatusLabel) renderRegistrationStatus(registrationStatusLabel, registrationStatus);
            if (!registrationStatus.configured || !registrationStatus.registered) {
                renderDevices([]);
            } else {
                // Read the latest registered peers from Go.
                const registeredDevices = await GetRegisteredDevices();
                renderDevices(registeredDevices);
            }
        }
        // Measure refresh time to decide how long the loading state should remain visible.
        const elapsedMilliseconds = Date.now() - refreshStartedAt;
        if (elapsedMilliseconds < 350) {
            await new Promise(resolve => window.setTimeout(resolve, 350 - elapsedMilliseconds));
        }
        if (refreshStatusElement) {
            refreshStatusElement.textContent = `· Updated ${new Date().toLocaleTimeString([], { hour: 'numeric', minute: '2-digit', second: '2-digit' })}`;
        }
    } catch (refreshError) {
        if (refreshStatusElement) refreshStatusElement.textContent = `· Refresh failed: ${friendlyConnectionError(refreshError)}`;
    } finally {
        devicesContainer?.classList.remove('is-refreshing');
        if (refreshButton) {
            refreshButton.disabled = false;
            refreshButton.classList.remove('is-refreshing');
        }
        if (refreshLabel) refreshLabel.textContent = 'Refresh';
    }
});

// Rabindra Neupane
// Track selected files independently of which rows are visible.
const selectedFileNames = new Set<string>();
let selectionSource = 'Synced Files';
// Find the sidebar text used for immediate transfer updates.
const recentFileActivity = document.getElementById('recent-activity');
// Find the collapsible area for raw transfer errors.
const transferErrorDetails = document.querySelector<HTMLDetailsElement>('#transfer-error-details');
// Find the element that holds the raw error text.
const transferErrorText = document.querySelector<HTMLElement>('#transfer-error-text');

let transferInProgress = false;
let transferPaused = false;

type TransferProgressEvent = {
    fileName: string;
    address: string;
    phase: string;
    chunksSent: number;
    totalChunks: number;
    bytesSent: number;
    totalBytes: number;
    preparationStep?: string;
    bytesPrepared?: number;
};

type TransferQueueEntry = {
    label: string;
    state: 'Queued' | 'Sending' | 'Complete' | 'Cancelled' | 'Failed';
};

// Find the active transfer card.
const transferProgressPanel = document.querySelector<HTMLElement>('#transfer-progress-panel');
// Find the scrollable area containing active and queued cards.
const transferProgressList = document.querySelector<HTMLElement>('#transfer-progress-list');
// Find where waiting transfers are rendered.
const queuedTransferCards = document.querySelector<HTMLElement>('#queued-transfer-cards');
// Find the title that describes the current file and phase.
const transferProgressTitle = document.querySelector<HTMLElement>('#transfer-progress-title');
// Find the line for chunk counts and other progress details.
const transferProgressDetail = document.querySelector<HTMLElement>('#transfer-progress-detail');
// Find the track that contains the progress indicator.
const transferProgressTrack = document.querySelector<HTMLElement>('.transfer-progress-track');
// Find the indicator whose width represents transfer completion.
const transferProgressBar = document.querySelector<HTMLElement>('#transfer-progress-bar');
// Find the control that pauses or resumes the active file.
const pauseTransferButton = document.querySelector<HTMLButtonElement>('#pause-transfer-button');
// Find the control that cancels the active file.
const cancelTransferButton = document.querySelector<HTMLButtonElement>('#cancel-transfer-button');
// Find the expandable summary for the transfer queue.
const transferQueue = document.querySelector<HTMLDetailsElement>('#transfer-queue');
// Find the label that shows the number of jobs.
const transferQueueCount = document.querySelector<HTMLElement>('#transfer-queue-count');
// Find where each queued job's current state is listed.
const transferQueueList = document.querySelector<HTMLUListElement>('#transfer-queue-list');
let transferQueueEntries: TransferQueueEntry[] = [];
// Keep completed, failed, and cancelled transfers from this session, newest first.
const recentTransfers: TransferQueueEntry[] = [];
let activeOutgoingTransfer: (Pick<TransferProgressEvent, 'fileName' | 'address'> & {
    cancellation?: Promise<boolean>;
    lastProgress?: TransferProgressEvent;
}) | null = null;

// Formats byte totals so live transfer details stay readable for large files.
function formatTransferBytes(byteCount: number): string {
    // Format progress in bytes, KiB, or MiB as the amount grows.
    if (byteCount < 1024) return `${byteCount} B`;
    if (byteCount < 1024 * 1024) return `${Math.round(byteCount / 1024)} KiB`;
    return `${(byteCount / (1024 * 1024)).toFixed(1)} MiB`;
}

// Displays one backend progress update in the compact transfer panel.
function renderTransferProgress(progress: TransferProgressEvent) {
    // Ignore queued events after the send finishes and updates from background sync.
    if (activeOutgoingTransfer?.fileName !== progress.fileName || activeOutgoingTransfer.address !== progress.address || activeOutgoingTransfer.cancellation) return;
    // Remember the previous update for comparisons between progress events.
    const previousProgress = activeOutgoingTransfer.lastProgress;
    activeOutgoingTransfer.lastProgress = progress;
    // Show prepared bytes before sending begins and sent bytes afterward.
    const preparing = progress.phase === 'Preparing';
    // Use the byte counter that matches the current phase.
    const completedBytes = preparing ? progress.bytesPrepared ?? 0 : progress.bytesSent;
    // Calculate the percent from bytes when available and chunks otherwise.
    const percent = progress.totalBytes > 0
        ? Math.min(100, Math.round((completedBytes / progress.totalBytes) * 100))
        : progress.totalChunks > 0 ? Math.min(100, Math.round((progress.chunksSent / progress.totalChunks) * 100)) : 0;
    if (transferProgressPanel) transferProgressPanel.hidden = false;
    if (transferProgressList) transferProgressList.hidden = false;
    if (cancelTransferButton) cancelTransferButton.disabled = false;
    if (pauseTransferButton && progress.phase !== 'Sending chunks') pauseTransferButton.disabled = true;
    if (pauseTransferButton && progress.phase === 'Sending chunks' && previousProgress?.phase !== progress.phase) pauseTransferButton.disabled = false;
    if (transferProgressTitle) transferProgressTitle.textContent = `${progress.phase}: ${progress.fileName}`;
    if (transferProgressDetail) {
        if (preparing) {
            // Name the step currently preparing the file.
            const step = progress.preparationStep ?? 'Starting transfer';
            transferProgressDetail.textContent = progress.totalBytes > 0
                ? `${step} · ${formatTransferBytes(completedBytes)} of ${formatTransferBytes(progress.totalBytes)}`
                : step;
        } else {
            transferProgressDetail.textContent = progress.totalChunks > 0
                ? `${progress.chunksSent} of ${progress.totalChunks} chunks · ${formatTransferBytes(progress.bytesSent)} of ${formatTransferBytes(progress.totalBytes)}`
                : `${formatTransferBytes(progress.bytesSent)} transferred`;
        }
    }
    if (transferProgressBar) transferProgressBar.style.width = `${percent}%`;
    if (transferProgressTrack) transferProgressTrack.setAttribute('aria-valuenow', String(percent));
    if (previousProgress && previousProgress.phase !== progress.phase && recentFileActivity) {
        recentFileActivity.textContent = `${progress.fileName}: ${progress.phase}.`;
    }
}

// Renders recent results and waiting transfers in the dock's expandable list.
function renderTransferQueue() {
    // Show waiting files as separate cards below the active transfer.
    renderQueuedTransferCards();
    if (!transferQueue || !transferQueueList || !transferQueueCount) return;
    const entries = [...recentTransfers, ...transferQueueEntries];
    transferQueue.hidden = entries.length === 0;
    transferQueueCount.textContent = entries.length === 1 ? '1 transfer' : `${entries.length} transfers`;
    // Keep the user's scroll position as transfer results arrive.
    const scrollTop = transferQueueList.scrollTop;
    transferQueueList.replaceChildren(...entries.map(queueEntry => {
        // Create one list item for each transfer in the summary.
        const item = document.createElement('li');
        // Create the label that identifies the queued file.
        const name = document.createElement('span');
        // Create the label for this job's current state.
        const state = document.createElement('span');
        name.textContent = queueEntry.label;
        name.title = queueEntry.label;
        state.textContent = queueEntry.state;
        item.append(name, state);
        return item;
    }));
    transferQueueList.scrollTop = scrollTop;
}

// Displays one progress card per waiting file while keeping the active card at the top.
function renderQueuedTransferCards() {
    if (!transferProgressList || !queuedTransferCards) return;
    // Build waiting cards only for files that have not started.
    const waiting = transferQueueEntries.filter(entry => entry.state === 'Queued');
    queuedTransferCards.replaceChildren(...waiting.map(entry => {
        // Create a waiting card for this queued transfer.
        const card = document.createElement('div');
        card.className = 'transfer-progress-panel transfer-progress-panel-queued';
        // Group the file name and queue status.
        const copy = document.createElement('div');
        copy.className = 'transfer-progress-copy';
        // Show the name that identifies this queued transfer.
        const title = document.createElement('strong');
        title.textContent = entry.label;
        title.title = entry.label;
        // Label the card as waiting to start.
        const status = document.createElement('span');
        status.textContent = 'Queued';
        // Draw the track for the queued progress card.
        const track = document.createElement('div');
        track.className = 'transfer-progress-track';
        copy.append(title, status);
        card.append(copy, track);
        return card;
    }));
    transferProgressList.hidden = waiting.length === 0 && transferProgressPanel?.hidden !== false;
}

// Updates one queue item after its transfer state changes.
function setTransferQueueState(label: string, state: Exclude<TransferQueueEntry['state'], 'Queued'>) {
    // Find the active or waiting job before changing its state.
    const queueIndex = transferQueueEntries.findIndex(entry => entry.label === label);
    const queueEntry = transferQueueEntries[queueIndex];
    if (!queueEntry) return;
    queueEntry.state = state;
    // Move finished jobs to the front of the session history.
    if (state !== 'Sending') {
        transferQueueEntries.splice(queueIndex, 1);
        recentTransfers.unshift(queueEntry);
    }
    renderTransferQueue();
}

// Rabindra Neupane
// Disables transfer action buttons while a sync, pull, or recovery is running.
function setTransferBusy(isBusy: boolean) {
    // Store whether a transfer is busy before updating the dock controls.
    transferInProgress = isBusy;
    if (!isBusy) {
        transferPaused = false;
        if (pauseTransferButton) pauseTransferButton.textContent = 'Pause';
        if (pauseTransferButton) pauseTransferButton.disabled = true;
        if (cancelTransferButton) cancelTransferButton.disabled = true;
    }
    updateTransferActionAvailability();
}

// Find the control that syncs changes automatically.
const autoSyncCheckbox = document.querySelector<HTMLInputElement>('#auto-sync-toggle');
// Find the label that shows the current chunk size.
const chunkSizeReadout = document.getElementById('chunk-size-readout');
// Collect the buttons that change chunk sizes.
const chunkPills = Array.from(document.querySelectorAll<HTMLButtonElement>('#chunk-size-pills .chunk-pill'));
// Find the action that fetches selected files from one peer.
const pullFileButton = document.querySelector<HTMLButtonElement>('#pull-file-button');
// Find the action that rebuilds and checks files from cached chunks.
const reconstructFileButton = document.querySelector<HTMLButtonElement>('#reconstruct-file-button');

// Updates action availability so the next required step is clear before a transfer starts.
function updateTransferActionAvailability() {
    // Check whether there is at least one file or folder selected.
    const hasSelectedFiles = selectedFileNames.size > 0;
    // Check whether a sync destination has been set.
    const hasDestination = Boolean(selectedDeviceAddress);
    // Require a single target for operations that read from a peer.
    const hasSpecificDestination = hasDestination && selectedDeviceID !== '__all__';
    // Require registration, selected files, and a destination before sending.
    const canTransfer = !transferInProgress && localRegistrationIsReady && hasSelectedFiles && hasDestination;
    // Enable pulling only while connected, idle, and pointed at one peer.
    const canPull = !transferInProgress && localRegistrationIsReady && hasSelectedFiles && hasSpecificDestination;
    // Allow local reconstruction when selected files are idle.
    const canReconstruct = !transferInProgress && hasSelectedFiles;
    // Describe each action and explain why it may be unavailable.
    const actionStates: Array<[string, boolean, string]> = [
        ['sync-now-button', canTransfer, canTransfer ? 'Sync the selected files' : 'Select file(s), connect this device, and choose an online destination'],
        ['send-whole-file-button', canTransfer, canTransfer ? 'Send the selected files as whole-file benchmarks' : 'Select file(s), connect this device, and choose an online destination'],
        ['pull-file-button', canPull, canPull ? 'Pull selected files from the chosen peer' : 'Select file(s) and one specific online peer'],
        ['reconstruct-file-button', canReconstruct, canReconstruct ? 'Reconstruct and verify selected files' : 'Select file(s) to reconstruct and verify']
    ];
    // Apply the availability and hint for each transfer action.
    for (const [buttonID, enabled, hint] of actionStates) {
        // Find the action being updated in the transfer controls.
        const actionButton = document.querySelector<HTMLButtonElement>(`#${buttonID}`);
        if (!actionButton) continue;
        actionButton.disabled = !enabled;
        actionButton.title = hint;
    }
    if (autoSyncCheckbox) {
        // Auto-sync can watch future changes before a file or destination is selected.
        autoSyncCheckbox.disabled = !hasWailsGo();
        const tooltip = hasSpecificDestination
            ? 'Enable auto-sync for the selected device'
            : 'Enable auto-sync for all online peers';
        autoSyncCheckbox.title = tooltip;
        const label = autoSyncCheckbox.labels?.[0];
        if (label) label.title = tooltip;
    }
}

let currentChunkSizeBytes = 4096;

function formatChunkSizeLabel(chunkSizeBytes: number): string {
    if (chunkSizeBytes >= 1024 * 1024) {
        const mib = chunkSizeBytes / (1024 * 1024);
        return `${Number.isInteger(mib) ? mib : mib.toFixed(1)} MiB`;
    }
    if (chunkSizeBytes >= 1024) {
        const kib = chunkSizeBytes / 1024;
        return `${Number.isInteger(kib) ? kib : kib.toFixed(1)} KiB`;
    }
    return `${chunkSizeBytes} B`;
}

// Rabindra Neupane
// Highlights the active chunk size pill and updates the KiB readout label.
function updateChunkSizeDisplay(chunkSizeBytes: number) {
    const changed = chunkSizeBytes !== currentChunkSizeBytes;
    currentChunkSizeBytes = chunkSizeBytes;
    // Show the active chunk size in KiB.
    if (chunkSizeReadout) chunkSizeReadout.textContent = `Chunk: ${formatChunkSizeLabel(chunkSizeBytes)}`;
    chunkPills.forEach(chunkPill => {
        chunkPill.classList.toggle('is-active', Number(chunkPill.dataset.chunkSize) === chunkSizeBytes);
    });
    if (changed) {
        void refreshSyncedFiles();
    }
}

// Rabindra Neupane
// Saves the selected fixed chunk size on the Go backend.
async function applyChunkSize(chunkSizeBytes: number) {
    // Save the new chunk size before updating the frontend display.
    try {
        await SetChunkSize(chunkSizeBytes);
        updateChunkSizeDisplay(chunkSizeBytes);
        window.dispatchEvent(new CustomEvent('filesync-settings-changed'));
        if (recentFileActivity) recentFileActivity.textContent = `Fixed chunk size set to ${chunkSizeBytes} bytes (${Math.round(chunkSizeBytes / 1024)} KiB).`;
    } catch (chunkSizeError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot update chunk size: ${chunkSizeError}`;
    }
}

// Rabindra Neupane
// Sends the auto-sync toggle state and current target peer to Go.
async function syncAutoSyncSetting() {
    if (!autoSyncCheckbox || !hasWailsGo()) return;
    // Use the existing all-peers target when the workspace has no selected device.
    const syncTarget = selectedDeviceID === '__all__' ? 'all' : (selectedDeviceAddress ?? 'all');
    try {
        await SetAutoSync(autoSyncCheckbox.checked, syncTarget);
    } catch (autoSyncError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not update auto-sync: ${autoSyncError}`;
    }
}

autoSyncCheckbox?.addEventListener('change', () => { void syncAutoSyncSetting(); });
chunkPills.forEach(chunkPill => {
    chunkPill.addEventListener('click', () => { void applyChunkSize(Number(chunkPill.dataset.chunkSize)); });
});

// Rabindra Neupane
// Reloads chunk size and auto-sync controls whenever Settings modifies them.
async function refreshWorkspaceControlsFromSettings() {
    if (!hasWailsGo()) return;
    try {
        // Read both sync preferences before refreshing the dock controls.
        const [activeChunkSize, autoSyncEnabled] = await Promise.all([GetChunkSize(), GetAutoSync()]);
        updateChunkSizeDisplay(activeChunkSize);
        if (autoSyncCheckbox) autoSyncCheckbox.checked = autoSyncEnabled;
    } catch {
        // Ignore startup sync while backend warms up.
    }
}

void refreshWorkspaceControlsFromSettings();
window.addEventListener('filesync-settings-changed', () => { void refreshWorkspaceControlsFromSettings(); });

// Rabindra Neupane
// Find the action that sends only the chunks the receiver needs.
const syncNowButton = document.querySelector<HTMLButtonElement>('#sync-now-button');
// Find the benchmark action that sends the complete file.
const wholeFileButton = document.querySelector<HTMLButtonElement>('#send-whole-file-button');

// Dismiss diagnostics on an outside press while leaving controls inside the popup usable.
const transferDiagnostics = document.querySelector<HTMLDetailsElement>('#transfer-diagnostics');
document.addEventListener('pointerdown', event => {
    if (transferDiagnostics?.open && event.target instanceof Node && !transferDiagnostics.contains(event.target)) {
        transferDiagnostics.open = false;
    }
}, { capture: true });
transferDiagnostics?.addEventListener('keydown', event => {
    // Return keyboard focus to the toggle when Escape closes the popup.
    if (event.key === 'Escape' && transferDiagnostics.open) {
        transferDiagnostics.open = false;
        transferDiagnostics.querySelector('summary')?.focus();
    }
});

// Rabindra Neupane
// Sends all selected files to the chosen peer (or every online peer) in incremental or whole-file mode.
async function transferSelectedFiles(wholeFileMode: boolean) {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0 || !selectedDeviceAddress) {
        if (recentFileActivity) recentFileActivity.textContent = 'Please select files and an online device first.';
        return;
    }

    let destinationTargets: { id: string; name: string; address: string }[] = [];
    try {
        // Recheck peer availability before starting the queued transfers.
        const registeredDevices = await GetRegisteredDevices();
        if (selectedDeviceID === '__all__') {
            destinationTargets = registeredDevices
                .filter(device => device.online && device.id !== ownDeviceID)
                .map(device => ({ id: device.id, name: device.name || device.id, address: listedDeviceAddress(device) }));
            if (destinationTargets.length === 0) {
                if (recentFileActivity) recentFileActivity.textContent = 'No online peers are available.';
                await refreshRegistration();
                return;
            }
        } else if (selectedDeviceID) {
            // Match the current destination against the freshly loaded peer list.
            const selectedDevice = registeredDevices.find(device => device.id === selectedDeviceID);
            if (!selectedDevice?.online) {
                selectedDeviceID = null;
                selectedDeviceAddress = null;
                if (recentFileActivity) {
                    recentFileActivity.textContent = 'The selected device is offline. Refresh the device list and choose an online device.';
                }
                await refreshRegistration();
                return;
            }
            destinationTargets = [{ id: selectedDevice.id, name: selectedDevice.name || selectedDevice.id, address: listedDeviceAddress(selectedDevice) }];
        } else {
            destinationTargets = [{ id: '', name: selectedDeviceAddress, address: selectedDeviceAddress }];
        }
    } catch (deviceLookupError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot verify the selected device: ${friendlyConnectionError(deviceLookupError)}`;
        return;
    }

    // Resolve folder selections to the regular files they contain.
    const fileNamesToTransfer = expandSelectedFileNames();
    if (fileNamesToTransfer.length === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'The selected folder has no files to sync yet.';
        return;
    }
    // Pick the action that initiated the current transfer.
    const activeActionButton = wholeFileMode ? wholeFileButton : syncNowButton;
    // Find the button label to show progress without replacing its icon.
    const buttonLabelElement = activeActionButton?.querySelector<HTMLElement>('.btn-label');
    // Save the original caption for use after the transfer ends.
    const originalButtonLabel = buttonLabelElement?.textContent ?? activeActionButton?.textContent ?? '';
    // Collect the outcomes to show the user after the queue finishes.
    const transferOutcomes: string[] = [];
    // Keep raw failures for the technical details area.
    const technicalErrors: string[] = [];
    transferPaused = false;
    transferQueueEntries = destinationTargets.flatMap(targetPeer => fileNamesToTransfer.map(fileName => ({
        label: destinationTargets.length > 1 ? `${fileName} → ${targetPeer.name}` : fileName,
        state: 'Queued'
    })));
    renderTransferQueue();
    if (transferErrorDetails) transferErrorDetails.hidden = true;
    if (transferErrorText) transferErrorText.textContent = '';
    setTransferBusy(true);
    if (pauseTransferButton) pauseTransferButton.disabled = false;
    if (buttonLabelElement) buttonLabelElement.textContent = wholeFileMode ? 'Sending whole file...' : 'Syncing...';
    try {
        // Send the selected files to each target peer in turn.
        for (const targetPeer of destinationTargets) {
            // Include the peer name in activity when sending to several devices.
            const peerPrefix = destinationTargets.length > 1 ? `[${targetPeer.name}] ` : '';
            // Process individual files in order for this destination.
            for (const [fileIndex, fileName] of fileNamesToTransfer.entries()) {
                // Name the job so the same file can appear once per destination.
                const queueLabel = destinationTargets.length > 1 ? `${fileName} → ${targetPeer.name}` : fileName;
                setTransferQueueState(queueLabel, 'Sending');
                if (recentFileActivity) recentFileActivity.textContent = [...transferOutcomes, `${peerPrefix}${fileIndex + 1}/${fileNamesToTransfer.length}: ${wholeFileMode ? 'Sending' : 'Syncing'} ${fileName}...`].join('\n');
                // Track the active file and endpoint so pause and cancel apply to this job.
                const outgoingTransfer: NonNullable<typeof activeOutgoingTransfer> = { fileName, address: targetPeer.address };
                activeOutgoingTransfer = outgoingTransfer;
                transferPaused = false;
                if (pauseTransferButton) {
                    pauseTransferButton.textContent = 'Pause';
                    pauseTransferButton.disabled = false;
                }
                renderTransferProgress({
                    ...activeOutgoingTransfer,
                    phase: 'Preparing',
                    chunksSent: 0, totalChunks: 0, bytesSent: 0, totalBytes: 0
                });
                // Wait for backend progress before exposing its cancellation control.
                if (cancelTransferButton) cancelTransferButton.disabled = true;
                try {
                    // Call the chosen transfer mode for the current file and peer.
                    const syncResult = wholeFileMode ? await SendWholeFileToPeer(targetPeer.address, fileName) : await SyncFileWithPeer(targetPeer.address, fileName);
                    if (syncResult.keepLocal) {
                        transferOutcomes.push(`${peerPrefix}${fileName}: receiver kept its newer version. Use "Pull Selected from Peer" to fetch it.`);
                    } else if (syncResult.conflictFile) {
                        transferOutcomes.push(`${peerPrefix}Conflict for ${fileName}. Receiver kept its file; incoming copy: ${syncResult.conflictFile}`);
                    } else {
                        // Summarize the verified transfer using the metrics for its mode.
                        const resultSummary = wholeFileMode ? 'Whole file verified on receiver.'
                            : `Verified on receiver. Sent ${syncResult.chunksSent} of ${syncResult.totalChunks} chunks (${syncResult.chunkBytesSent} bytes of chunk data; excludes metadata and HTTP overhead).`;
                        transferOutcomes.push(`${peerPrefix}${fileName}: ${resultSummary}${syncResult.baseUpdated ? '' : ' Local file changed during transfer; latest edits are not confirmed synced.'}`);
                    }
                    setTransferQueueState(queueLabel, 'Complete');
                } catch (transferError) {
                    // Handle cancellation separately so it is not shown as a failed transfer.
                    if (await outgoingTransfer.cancellation) {
                        transferOutcomes.push(`${peerPrefix}${fileName}: transfer cancelled.`);
                        setTransferQueueState(queueLabel, 'Cancelled');
                    } else {
                        transferOutcomes.push(`${peerPrefix}Failed to ${wholeFileMode ? 'send' : 'sync'} ${fileName}: ${friendlyTransferError(transferError)}`);
                        technicalErrors.push(`${peerPrefix}${fileName}: ${String(transferError ?? 'Unknown transfer error')}`);
                        setTransferQueueState(queueLabel, 'Failed');
                    }
                } finally {
                    // Finish the cancellation call before the next file can become active.
                    await outgoingTransfer.cancellation;
                    // Clear this file's progress as soon as its send completes or stops.
                    activeOutgoingTransfer = null;
                    if (transferProgressPanel) transferProgressPanel.hidden = true;
                    renderQueuedTransferCards();
                }
            }
        }
        await refreshSyncedFiles();
    } finally {
        setTransferBusy(false);
        if (buttonLabelElement) buttonLabelElement.textContent = originalButtonLabel;
        if (recentFileActivity) recentFileActivity.textContent = transferOutcomes.join('\n');
        if (technicalErrors.length > 0 && transferErrorDetails && transferErrorText) {
            transferErrorText.textContent = technicalErrors.join('\n');
            transferErrorDetails.hidden = false;
        }
    }
}

// Pauses or resumes the active incremental transfer on the backend.
pauseTransferButton?.addEventListener('click', async () => {
    // Capture the active transfer before sending its pause or resume request.
    const outgoingTransfer = activeOutgoingTransfer;
    if (!outgoingTransfer || outgoingTransfer.cancellation) return;
    // Switch to the opposite pause state for this transfer.
    const nextPausedState = !transferPaused;
    pauseTransferButton.disabled = true;
    try {
        await SetTransferPaused(nextPausedState);
        if (activeOutgoingTransfer !== outgoingTransfer || outgoingTransfer.cancellation) return;
        transferPaused = nextPausedState;
        pauseTransferButton.textContent = transferPaused ? 'Resume' : 'Pause';
        if (transferProgressDetail) transferProgressDetail.textContent = transferPaused ? 'Transfer paused. Resume when ready.' : 'Transfer resumed.';
        if (recentFileActivity) recentFileActivity.textContent = `${outgoingTransfer.fileName}: transfer ${transferPaused ? 'paused' : 'resumed'}.`;
    } catch (pauseError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot change transfer state: ${friendlyTransferError(pauseError)}`;
    } finally {
        if (activeOutgoingTransfer === outgoingTransfer) pauseTransferButton.disabled = Boolean(outgoingTransfer.cancellation);
    }
});

// Cancels only the file currently sending and leaves the rest of the queue in place.
cancelTransferButton?.addEventListener('click', async () => {
    // Capture the active transfer so its cancel action cannot target another file.
    const outgoingTransfer = activeOutgoingTransfer;
    if (!outgoingTransfer || outgoingTransfer.cancellation) return;
    cancelTransferButton.disabled = true;
    // Keep the active card visible until local work and any rollback have stopped.
    if (pauseTransferButton) pauseTransferButton.disabled = true;
    if (transferProgressTitle) transferProgressTitle.textContent = `Cancelling: ${outgoingTransfer.fileName}`;
    if (transferProgressDetail) transferProgressDetail.textContent = 'Waiting for this file to stop…';
    if (recentFileActivity) recentFileActivity.textContent = `${outgoingTransfer.fileName}: cancelling transfer…`;
    outgoingTransfer.cancellation = CancelActiveTransfer().catch(cancelError => {
        if (recentFileActivity) recentFileActivity.textContent = `${outgoingTransfer.fileName}: could not cancel transfer. ${friendlyTransferError(cancelError)}`;
        return false;
    });
    if (!await outgoingTransfer.cancellation && activeOutgoingTransfer === outgoingTransfer) {
        outgoingTransfer.cancellation = undefined;
        // Read the last progress update before restoring the card's controls.
        const lastProgress = outgoingTransfer.lastProgress;
        if (lastProgress) {
            renderTransferProgress(lastProgress);
            if (pauseTransferButton) pauseTransferButton.disabled = lastProgress.phase !== 'Sending chunks';
        }
    }
});

pullFileButton?.addEventListener('click', async () => {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0 || !selectedDeviceAddress || selectedDeviceID === '__all__') {
        if (recentFileActivity) recentFileActivity.textContent = 'Select file(s) and one specific online peer to pull from.';
        return;
    }
    // Expand selected folders to the files that can be pulled.
    const filesToPull = expandSelectedFileNames();
    if (filesToPull.length === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'The selected folder has no files to pull.';
        return;
    }
    setTransferBusy(true);
    // Collect a separate result for each requested file.
    const pullOutcomes: string[] = [];
    try {
        // Fetch each requested file and record its outcome.
        for (const fileName of filesToPull) {
            try {
                // Ask the selected peer for this file and read the verified result.
                const pullResult = await PullFileFromPeer(selectedDeviceAddress, fileName);
                if (pullResult.keepLocal) pullOutcomes.push(`Pull ${fileName}: local version is already newer.`);
                else if (pullResult.conflictFile) pullOutcomes.push(`Pull ${fileName}: conflict preserved at ${pullResult.conflictFile}.`);
                else pullOutcomes.push(`Pulled ${fileName}: fetched ${pullResult.chunksSent}/${pullResult.totalChunks} chunks (${pullResult.chunkBytesSent} bytes).`);
            } catch (pullError) {
                pullOutcomes.push(`Pull ${fileName} failed: ${friendlyTransferError(pullError)}`);
            }
        }
        await refreshSyncedFiles();
    } finally {
        setTransferBusy(false);
        if (recentFileActivity) recentFileActivity.textContent = pullOutcomes.join('\n');
    }
});

reconstructFileButton?.addEventListener('click', async () => {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'Select file(s) to reconstruct and verify.';
        return;
    }
    // Expand selected folders before reconstructing their files.
    const filesToReconstruct = expandSelectedFileNames();
    if (filesToReconstruct.length === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'The selected folder has no files to reconstruct.';
        return;
    }
    setTransferBusy(true);
    // Collect the reconstruction result from each selected file.
    const reconstructOutcomes: string[] = [];
    try {
        // Rebuild each selected file from its cached chunks.
        for (const fileName of filesToReconstruct) {
            try {
                await ReconstructStoredFileContents(fileName);
                reconstructOutcomes.push(`Reconstructed and verified ${fileName} in Reconstructed Files.`);
            } catch (reconstructError) {
                reconstructOutcomes.push(`Reconstruct ${fileName} failed: ${reconstructError}`);
            }
        }
    } finally {
        setTransferBusy(false);
        if (recentFileActivity) recentFileActivity.textContent = reconstructOutcomes.join('\n');
    }
});

syncNowButton?.addEventListener('click', () => { void transferSelectedFiles(false); });
wholeFileButton?.addEventListener('click', () => { void transferSelectedFiles(true); });

// Rabindra Neupane
// File picker implementation: Nisham Karki. Working-folder selection: Rabindra Neupane.
const selectFileButton = document.querySelector<HTMLButtonElement>('#select-file-button');
// Find the field used to search by file name.
const fileSearchInput = document.querySelector<HTMLInputElement>('#file-search-input');
// Find the filter for sync status.
const fileStatusFilterInput = document.querySelector<HTMLSelectElement>('#file-status-filter-input');
// Find the filter for the modified date.
const fileDateFilterInput = document.querySelector<HTMLSelectElement>('#file-date-filter-input');
// Find the filter for file categories.
const fileTypeFilterInput = document.querySelector<HTMLSelectElement>('#file-type-filter-input');
// Find the filter for file sizes.
const fileSizeFilterInput = document.querySelector<HTMLSelectElement>('#file-size-filter-input');
// Find the date range fields shown for the Custom option.
const customDateRange = document.querySelector<HTMLElement>('#custom-date-range');
// Find the first date included in a custom range.
const fileDateStartInput = document.querySelector<HTMLInputElement>('#file-date-start');
// Find the last date included in a custom range.
const fileDateEndInput = document.querySelector<HTMLInputElement>('#file-date-end');
// Find the disclosure that holds the file filters.
const fileFilterMenu = document.querySelector<HTMLDetailsElement>('.file-filter-menu');
// Find the summary text that counts active filters.
const fileFilterSummary = document.querySelector<HTMLElement>('#file-filter-summary span:last-child');
// Find the action that reloads the file list.
const refreshFilesButton = document.querySelector<HTMLButtonElement>('#refresh-files-button');
// Find the refresh label that changes while loading.
const refreshFilesLabel = document.querySelector<HTMLElement>('#refresh-files-label');
// Find the workspace panel that reflects the refresh state.
const fileDetailsPanel = document.querySelector<HTMLElement>('.file-details');
// Find the overlay that marks the list as refreshing.
const fileRefreshOverlay = document.querySelector<HTMLElement>('#file-refresh-overlay');
let fileListRefreshing = false;
let fileListSignature = '';
let fileSearchTerm = '';
let fileStatusFilter = '';
let fileDateFilter = 'all';
let fileTypeFilter = '';
let fileSizeFilter = '';
let currentFolderPath = '';
let allSyncedEntries: { name: string; size: number; modified: string; isDir?: boolean }[] = [];
let draggedEntryPaths: string[] = [];
let leftDragSelecting = false;
let leftDragTargetChecked = true;
let leftDragAnchorName: string | null = null;
let leftDragActivated = false;
let suppressNextRowClick = false;

// Add or remove one entry from the active file selection.
function applySelectionState(entryName: string, isChecked: boolean) {
    if (!entryName) return;
    // Update the shared selection before redrawing the checkboxes.
    if (isChecked) selectedFileNames.add(entryName);
    else selectedFileNames.delete(entryName);
    selectionSource = 'Synced Files';
    updateFileSelection();
}

// Finish drag selection and suppress any leftover click.
function endLeftDragSelection() {
    // Ignore mouse release when no drag selection is active.
    if (!leftDragSelecting) return;
    if (leftDragActivated) suppressNextRowClick = true;
    leftDragSelecting = false;
    leftDragAnchorName = null;
    leftDragActivated = false;
    document.getElementById('synced-file-list')?.classList.remove('is-left-selecting');
}

window.addEventListener('mousemove', mouseEvent => {
    if (!leftDragSelecting) return;
    // Find what is under the pointer while selecting rows.
    const hoveredElement = document.elementFromPoint(mouseEvent.clientX, mouseEvent.clientY);
    // Match the hovered element to its workspace table row.
    const hoveredRow = hoveredElement?.closest<HTMLTableRowElement>('#synced-file-list tr[data-entry-name]');
    // Read the path used to identify this file or folder.
    const entryName = hoveredRow?.dataset.entryName;
    if (!entryName) return;
    if (!leftDragActivated && leftDragAnchorName) {
        if (entryName === leftDragAnchorName) return;
        leftDragActivated = true;
        applySelectionState(leftDragAnchorName, leftDragTargetChecked);
    }
    if (leftDragActivated) {
        applySelectionState(entryName, leftDragTargetChecked);
    }
});

window.addEventListener('mouseup', mouseEvent => {
    if (mouseEvent.button === 0 || leftDragSelecting) endLeftDragSelection();
});
window.addEventListener('blur', endLeftDragSelection);

// Clear file/folder selection when clicking blank space in the workspace.
document.getElementById('sync-dashboard-panel')?.addEventListener('click', clickEvent => {
    if (selectedFileNames.size === 0) return;
    if (suppressNextRowClick) {
        suppressNextRowClick = false;
        return;
    }
    // Read the click target to tell whether the file table handled it.
    const target = clickEvent.target as HTMLElement | null;
    if (!target) return;
    if (target.closest('#synced-file-list tr, #sync-destination-section, .header-actions, .file-table-tools, .folder-breadcrumbs, .file-actions-menu, button, input, select, label, summary, a, [role="menu"], [role="listbox"]')) {
        return;
    }
    selectedFileNames.clear();
    updateFileSelection();
});

// Check whether any dragged item can be moved to this folder.
function canDropOntoFolder(paths: string[], targetFolder: string): boolean {
    // Allow at least one valid move and reject drops into an item's own subtree.
    return paths.some(sourcePath =>
        sourcePath
        && sourcePath !== targetFolder
        && parentFolderOf(sourcePath) !== targetFolder
        && !targetFolder.startsWith(`${sourcePath}/`),
    );
}

// Return the parent folder for a relative workspace path.
function parentFolderOf(relPath: string): string {
    // Find the separator before the final path segment.
    const slashIndex = relPath.lastIndexOf('/');
    return slashIndex > 0 ? relPath.slice(0, slashIndex) : '';
}

// Return just the name at the end of a workspace path.
function baseNameOf(relPath: string): string {
    // Find where the final path segment starts.
    const slashIndex = relPath.lastIndexOf('/');
    return slashIndex >= 0 ? relPath.slice(slashIndex + 1) : relPath;
}

// Expands any selected folders into all regular files inside them for peer transfers.
function expandSelectedFileNames(): string[] {
    // Keep each transfer path once even when selections overlap.
    const expanded = new Set<string>();
    // Record which selected paths represent folders.
    const dirSet = new Set(allSyncedEntries.filter(entry => entry.isDir).map(entry => entry.name));
    // Collect descendants into a set so overlapping selections send each file once.
    for (const selectedName of selectedFileNames) {
        if (dirSet.has(selectedName)) {
            // Add a slash so files with similar names are excluded.
            const prefix = `${selectedName}/`;
            // Find regular files under this selected folder.
            for (const entry of allSyncedEntries) {
                if (!entry.isDir && entry.name.startsWith(prefix)) {
                    expanded.add(entry.name);
                }
            }
        } else {
            expanded.add(selectedName);
        }
    }
    return [...expanded];
}

// Move the valid entries and report any failures individually.
async function moveEntriesIntoFolder(sourceRelPaths: string[], targetFolderRelPath: string) {
    // Exclude paths that are already there or would create a folder loop.
    const movablePaths = sourceRelPaths.filter(sourcePath =>
        sourcePath
        && sourcePath !== targetFolderRelPath
        && parentFolderOf(sourcePath) !== targetFolderRelPath
        && !targetFolderRelPath.startsWith(`${sourcePath}/`),
    );
    if (movablePaths.length === 0) return;

    let movedCount = 0;
    // Collect any files that could not be moved.
    const moveErrors: string[] = [];
    // Record each move separately so the activity can report partial success.
    for (const sourceRelPath of movablePaths) {
        try {
            // Move the entry in Go and read its resulting workspace path.
            const movedPath = await MoveSyncedEntry(sourceRelPath, targetFolderRelPath);
            if (selectedFileNames.has(sourceRelPath)) {
                selectedFileNames.delete(sourceRelPath);
                selectedFileNames.add(movedPath);
            }
            movedCount++;
        } catch (moveError) {
            moveErrors.push(`${baseNameOf(sourceRelPath)}: ${moveError}`);
        }
    }
    fileListSignature = '';
    await refreshSyncedFiles();
    if (recentFileActivity) {
        // Use the workspace name when the target is its root.
        const destLabel = targetFolderRelPath || 'Synced Files';
        if (moveErrors.length > 0 && movedCount === 0) {
            recentFileActivity.textContent = `Could not move: ${moveErrors.join('; ')}`;
        } else if (movedCount === 1) {
            recentFileActivity.textContent = `Moved ${baseNameOf(movablePaths[0])} into ${destLabel}.`;
        } else if (movedCount > 1) {
            recentFileActivity.textContent = `Moved ${movedCount} items into ${destLabel}.`;
        }
    }
}

// Rebuild the clickable path from the workspace root to the open folder.
function renderFolderBreadcrumbs() {
    // Find where to display the folder navigation.
    const breadcrumbNav = document.getElementById('folder-breadcrumbs');
    if (!breadcrumbNav) return;
    breadcrumbNav.replaceChildren();

    // Start the path with the root folder.
    const segments: { label: string; path: string }[] = [{ label: 'Synced Files', path: '' }];
    if (currentFolderPath) {
        let runningPath = '';
        // Accumulate the path so each breadcrumb can open its own folder.
        for (const part of currentFolderPath.split('/')) {
            runningPath = runningPath ? `${runningPath}/${part}` : part;
            segments.push({ label: part, path: runningPath });
        }
    }

    segments.forEach((segment, index) => {
        if (index > 0) {
            // Separate this folder from the preceding breadcrumb.
            const separator = document.createElement('span');
            separator.className = 'breadcrumb-separator';
            separator.appendChild(createLucideIcon(ChevronRight, { size: 13 }));
            breadcrumbNav.appendChild(separator);
        }
        // Make each folder in the path clickable.
        const crumbButton = document.createElement('button');
        crumbButton.type = 'button';
        crumbButton.className = 'breadcrumb-button';
        if (index === segments.length - 1) crumbButton.classList.add('is-current');
        crumbButton.textContent = segment.label;
        crumbButton.dataset.folderPath = segment.path;
        crumbButton.addEventListener('click', () => {
            currentFolderPath = segment.path;
            fileListSignature = '';
            void refreshSyncedFiles();
        });
        crumbButton.addEventListener('dragover', dragEvent => {
            if (!canDropOntoFolder(draggedEntryPaths, segment.path)) return;
            dragEvent.preventDefault();
            crumbButton.classList.add('is-drop-target');
        });
        crumbButton.addEventListener('dragleave', () => {
            crumbButton.classList.remove('is-drop-target');
        });
        crumbButton.addEventListener('drop', dragEvent => {
            dragEvent.preventDefault();
            crumbButton.classList.remove('is-drop-target');
            // Read the dragged path from the browser if the local list is empty.
            const fallbackPath = dragEvent.dataTransfer?.getData('text/plain') || '';
            // Prefer the full selection stored by the workspace during drag.
            const pathsToMove = draggedEntryPaths.length > 0 ? [...draggedEntryPaths] : (fallbackPath ? [fallbackPath] : []);
            draggedEntryPaths = [];
            if (pathsToMove.length > 0) void moveEntriesIntoFolder(pathsToMove, segment.path);
        });
        breadcrumbNav.appendChild(crumbButton);
    });
}

// Rabindra Neupane
// Caps the file table scroll height to six visible rows.
function sizeFileList() {
    // Find the viewport that will scroll when rows exceed the visible limit.
    const scrollViewport = document.querySelector<HTMLElement>('.file-table-scroll');
    // Find the table used to measure the rows.
    const filesTableElement = document.querySelector<HTMLTableElement>('.file-table');
    if (!scrollViewport || !filesTableElement) return;
    // Read the rendered rows from the table body.
    const tableRows = filesTableElement.tBodies[0]?.rows;
    if (!tableRows?.length) {
        scrollViewport.style.maxHeight = '';
        return;
    }
    // Measure the sixth row to give the remaining files an inner scrollbar.
    const lastVisibleRow = tableRows[Math.min(6, tableRows.length) - 1];
    // Measure from the table top through the last row that should be visible.
    const visibleHeight = lastVisibleRow.getBoundingClientRect().bottom - filesTableElement.getBoundingClientRect().top;
    scrollViewport.style.maxHeight = `${Math.ceil(visibleHeight)}px`;
}

// Recalculate the file list height when the table changes size.
const fileTableObserver = new ResizeObserver(sizeFileList);
// Find the table to observe for height changes.
const fileTable = document.querySelector('.file-table');
if (fileTable) fileTableObserver.observe(fileTable);
window.addEventListener('beforeunload', () => fileTableObserver.disconnect());

// Rabindra Neupane
// Synchronizes row checkboxes, the select-all checkbox, and selection counters.
function updateFileSelection() {
    const summaryEl = document.getElementById('selected-files');
    if (summaryEl) {
        summaryEl.textContent = selectedFileNames.size
            ? `${selectionSource} (${selectedFileNames.size} selected): ${[...selectedFileNames].join(', ')}`
            : 'No files selected';
    }

    const rowChecks = Array.from(document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]'));
    for (const cb of rowChecks) {
        cb.checked = selectedFileNames.has(cb.value);
        const tr = cb.closest('tr');
        tr?.classList.toggle('selected-file', cb.checked);
        const nameCell = tr?.querySelector<HTMLElement>('.file-name-cell');
        if (nameCell) nameCell.draggable = cb.checked;
    }

    const countEl = document.getElementById('selected-file-count');
    if (countEl) {
        countEl.textContent = `${selectedFileNames.size} file${selectedFileNames.size === 1 ? '' : 's'} selected`;
    }

    const masterCheck = document.querySelector<HTMLInputElement>('#select-all-files');
    if (masterCheck) {
        masterCheck.checked = rowChecks.length > 0 && rowChecks.every(cb => cb.checked);
        masterCheck.indeterminate = selectedFileNames.size > 0 && !masterCheck.checked;
    }
    updateTransferActionAvailability();
}

// Rabindra Neupane
function formatFileSize(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10 * 1024 ? 1 : 0)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function formatChunkSize(bytes?: number): string {
    if (!bytes || bytes <= 0) return '—';
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KiB`;
    return `${(bytes / (1024 * 1024)).toFixed(bytes % (1024 * 1024) === 0 ? 0 : 1)} MiB`;
}

// Rabindra Neupane
function formatModifiedTime(rawTs: string): string {
    const dt = new Date(rawTs);
    return Number.isNaN(dt.getTime()) ? rawTs : dt.toLocaleString();
}

function matchesModifiedDate(rawTs: string): boolean {
    if (fileDateFilter === 'all') return true;
    const dt = new Date(rawTs);
    if (Number.isNaN(dt.getTime())) return false;

    if (fileDateFilter === 'custom') {
        const from = fileDateStartInput?.value ? new Date(`${fileDateStartInput.value}T00:00:00`) : null;
        const to = fileDateEndInput?.value ? new Date(`${fileDateEndInput.value}T23:59:59.999`) : null;
        return (!from || dt >= from) && (!to || dt <= to);
    }

    const now = new Date();
    const todayMidnight = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    if (fileDateFilter === 'today') return dt >= todayMidnight;

    const lookbackDays = fileDateFilter === 'week' ? 7 : 30;
    const cutoff = new Date(todayMidnight);
    cutoff.setDate(cutoff.getDate() - lookbackDays);
    return dt >= cutoff;
}

// fileCategory groups common extensions without asking the backend to infer a file's contents.
function fileCategory(fileName: string): string {
    // Normalize the extension so category matching ignores case.
    const extension = fileName.includes('.') ? fileName.slice(fileName.lastIndexOf('.')).toLowerCase() : '';
    if (['.txt', '.doc', '.docx', '.rtf', '.odt', '.md'].includes(extension)) return 'document';
    if (['.csv', '.xls', '.xlsx', '.ods'].includes(extension)) return 'spreadsheet';
    if (extension === '.pdf') return 'pdf';
    if (['.png', '.jpg', '.jpeg', '.gif', '.webp', '.bmp', '.svg'].includes(extension)) return 'image';
    if (['.mp4', '.mov', '.avi', '.mkv', '.webm'].includes(extension)) return 'video';
    return 'other';
}

// matchesFileSize applies the selected byte range using binary megabyte boundaries.
function matchesFileSize(sizeBytes: number): boolean {
    // Compare sizes in bytes using the selected binary size boundaries.
    const tenMegabytes = 10 * 1024 * 1024;
    // Set the upper boundary of the middle file-size range.
    const hundredMegabytes = 100 * 1024 * 1024;
    if (fileSizeFilter === 'small') return sizeBytes < tenMegabytes;
    if (fileSizeFilter === 'medium') return sizeBytes >= tenMegabytes && sizeBytes <= hundredMegabytes;
    if (fileSizeFilter === 'large') return sizeBytes > hundredMegabytes;
    return true;
}

// updateFileFilterSummary shows when one or more optional filters are narrowing the list.
function updateFileFilterSummary() {
    // Count only the filters that are currently narrowing the list.
    const activeCount = [fileStatusFilter, fileTypeFilter, fileSizeFilter, fileDateFilter !== 'all' ? fileDateFilter : ''].filter(Boolean).length;
    if (fileFilterSummary) {
        fileFilterSummary.textContent = activeCount ? `Filters (${activeCount})` : 'Filters';
    }
    // Find the control that resets all active filters.
    const clearFiltersButton = document.getElementById('clear-filters-button') as HTMLButtonElement | null;
    if (clearFiltersButton) {
        clearFiltersButton.disabled = activeCount === 0;
    }
}

// renderFileStatusFilter keeps all core FileSync statuses plus any backend-reported statuses available.
function renderFileStatusFilter(fileStatuses: Record<string, string>) {
    if (!fileStatusFilterInput) return;
    // Keep the standard statuses available even when no files match them.
    const knownStatuses = ['Local only', 'Modified', 'Synced', 'Conflict'];
    // Merge known statuses with statuses currently reported by Go.
    const availableStatuses = [...new Set([...knownStatuses, ...Object.values(fileStatuses).filter(Boolean)])]
        .sort((firstStatus, secondStatus) => firstStatus.localeCompare(secondStatus));
    if (fileStatusFilter && !availableStatuses.includes(fileStatusFilter)) fileStatusFilter = '';
    fileStatusFilterInput.replaceChildren(new Option('All statuses', ''));
    // Add each available status to the filter control.
    for (const status of availableStatuses) fileStatusFilterInput.appendChild(new Option(status, status));
    fileStatusFilterInput.value = fileStatusFilter;
}

let activeFileActionsMenu: HTMLDivElement | null = null;
let activeFileActionsButton: HTMLButtonElement | null = null;

// closeFileActionsMenu removes the currently open per-file overflow menu.
function closeFileActionsMenu() {
    // Remove the menu before clearing the active trigger.
    activeFileActionsMenu?.remove();
    if (activeFileActionsButton) activeFileActionsButton.setAttribute('aria-expanded', 'false');
    activeFileActionsMenu = null;
    activeFileActionsButton = null;
}

// selectSingleFile makes an overflow action operate on exactly the chosen table row.
function selectSingleFile(fileName: string) {
    // Replace the previous selection with the file that owns the action menu.
    selectedFileNames.clear();
    selectedFileNames.add(fileName);
    selectionSource = 'File actions';
    updateFileSelection();
}

// pullSingleFile fetches the selected file from the one currently selected peer.
async function pullSingleFile(fileName: string) {
    // Require one specific peer so a pull has a single source.
    if (!selectedDeviceAddress || selectedDeviceID === '__all__') {
        if (recentFileActivity) recentFileActivity.textContent = 'Choose one online device before fetching a file.';
        return;
    }
    setTransferBusy(true);
    try {
        // Fetch the file and read the resulting verification or conflict status.
        const pullResult = await PullFileFromPeer(selectedDeviceAddress, fileName);
        if (recentFileActivity) {
            recentFileActivity.textContent = pullResult.keepLocal
                ? `${fileName}: this device already has the newer version.`
                : pullResult.conflictFile
                    ? `${fileName}: conflict preserved at ${pullResult.conflictFile}.`
                    : `${fileName}: fetched ${pullResult.chunksSent}/${pullResult.totalChunks} chunks from the selected peer.`;
        }
        await refreshSyncedFiles();
    } catch (pullError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not fetch ${fileName}: ${friendlyTransferError(pullError)}`;
    } finally {
        setTransferBusy(false);
    }
}

// reconstructSingleFile rebuilds the cached file and verifies its chunk hashes.
async function reconstructSingleFile(fileName: string) {
    setTransferBusy(true);
    try {
        await ReconstructStoredFileContents(fileName);
        if (recentFileActivity) recentFileActivity.textContent = `${fileName}: reconstructed and SHA-256 verified in Reconstructed Files.`;
    } catch (reconstructionError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not verify ${fileName}: ${reconstructionError}`;
    // Show a verification failure in the activity panel.
    } finally {
        setTransferBusy(false);
    }
}

// archiveSingleFile keeps a protected archive copy before removing the workspace file.
async function archiveSingleFile(fileName: string) {
    const confirmed = await showConfirmDialog({
        title: 'Archive File?',
        message: `Move ${fileName} to Archive? The file will leave Synced Files but remain restorable from Archive.`,
        confirmLabel: 'Archive File',
        variant: 'danger',
    });
    if (!confirmed) return;
    try {
        await ArchiveSyncedFile(fileName);
        // Drop the archived file from the active selection before refreshing.
        selectedFileNames.delete(fileName);
        updateFileSelection();
        await refreshSyncedFiles();
        if (recentFileActivity) recentFileActivity.textContent = `${fileName}: archived and removed from Synced Files.`;
    } catch (archiveError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not archive ${fileName}: ${archiveError}`;
    }
}

// saveSingleFileToComputer copies one file through the native Save dialog without removing it from FileSync.
async function saveSingleFileToComputer(fileName: string) {
    try {
        // Ask the native Save dialog where to copy this file.
        const savedPath = await SaveSyncedFileToComputer(fileName);
        // Distinguish a finished export from a canceled Save dialog.
        if (recentFileActivity) recentFileActivity.textContent = savedPath
            ? `${fileName}: saved to ${savedPath}.`
            : `${fileName}: save canceled.`;
    } catch (saveError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not save ${fileName}: ${saveError}`;
    }
}

// createFileActionButton builds one compact menu item with an optional unavailable hint.
function createFileActionButton(label: string, disabled: boolean, hint: string, action: () => void) {
    // Use a native button for this file action.
    const menuButton = document.createElement('button');
    menuButton.type = 'button';
    menuButton.className = 'file-actions-item';
    menuButton.textContent = label;
    menuButton.disabled = disabled;
    menuButton.title = disabled ? hint : label;
    menuButton.addEventListener('click', () => {
        if (menuButton.disabled) return;
        closeFileActionsMenu();
        action();
    });
    return menuButton;
}

// Moves the folder and its contents to Archive after user confirmation.
async function deleteSingleFolder(folderName: string) {
    const confirmed = await showConfirmDialog({
        title: 'Move Folder to Archive?',
        message: `Move "${folderName}" and everything inside it to Archive? You can restore the folder from Archive.`,
        confirmLabel: 'Archive Folder',
        variant: 'danger',
    });
    if (!confirmed) return;
    try {
        await DeleteSyncedFolder(folderName);
        selectedFileNames.delete(folderName);
        // Clear selected descendants because those files left the workspace too.
        for (const selectedName of [...selectedFileNames]) {
            if (selectedName.startsWith(`${folderName}/`)) selectedFileNames.delete(selectedName);
        }
        if (currentFolderPath === folderName || currentFolderPath.startsWith(`${folderName}/`)) {
            currentFolderPath = parentFolderOf(folderName);
        }
        fileListSignature = '';
        await refreshSyncedFiles();
        if (recentFileActivity) recentFileActivity.textContent = `Moved folder ${folderName} to Archive.`;
    } catch (deleteError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not delete folder ${folderName}: ${deleteError}`;
    }
}

// renameSingleEntry prompts for a new name and renames the selected file or folder in place.
async function renameSingleEntry(fileName: string, isFolder: boolean) {
    const currentName = baseNameOf(fileName);
    const dotIndex = !isFolder ? currentName.lastIndexOf('.') : -1;
    const ext = dotIndex > 0 ? currentName.slice(dotIndex) : '';
    const stem = ext ? currentName.slice(0, dotIndex) : currentName;
    const promptLabel = ext
        ? `Rename file "${currentName}" (keeps ${ext}) to:`
        : `Rename ${isFolder ? 'folder' : 'file'} "${currentName}" to:`;
    const nextName = await showPromptDialog({
        title: isFolder ? 'Rename Folder' : 'Rename File',
        message: promptLabel,
        defaultValue: stem,
        confirmLabel: 'Rename',
    });
    if (nextName === null) return;
    let trimmed = nextName.trim();
    if (!trimmed) return;
    if (ext && !trimmed.toLowerCase().endsWith(ext.toLowerCase())) {
        trimmed = `${trimmed}${ext}`;
    }
    if (trimmed === currentName) return;
    try {
        const renamedPath = await RenameSyncedEntry(fileName, trimmed);
        if (selectedFileNames.has(fileName)) {
            selectedFileNames.delete(fileName);
            selectedFileNames.add(renamedPath);
        }
        fileListSignature = '';
        await refreshSyncedFiles();
        if (recentFileActivity) recentFileActivity.textContent = `Renamed ${currentName} to ${baseNameOf(renamedPath)}.`;
    } catch (renameError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not rename ${currentName}: ${renameError}`;
    }
}

// openFileActionsMenu displays single-file or folder actions without clipping inside the table.
function openFileActionsMenu(actionButton: HTMLButtonElement | null, fileName: string, isFolder = false, anchorPoint?: { x: number; y: number }) {
    // Treat a second click on the same row menu button as a close action.
    if (!anchorPoint && actionButton && activeFileActionsButton === actionButton) {
        closeFileActionsMenu();
        return;
    }
    closeFileActionsMenu();
    // Require one peer for actions that fetch a file.
    const hasSpecificPeer = Boolean(selectedDeviceAddress) && selectedDeviceID !== '__all__';
    // Offer Sync when the app is connected, idle, and has a destination.
    const canSync = !transferInProgress && localRegistrationIsReady && Boolean(selectedDeviceAddress);
    // Offer Fetch when exactly one destination can provide the file.
    const canFetch = !transferInProgress && localRegistrationIsReady && hasSpecificPeer;
    // Create the menu for this file or folder.
    const menu = document.createElement('div');
    menu.className = 'file-actions-menu';
    menu.setAttribute('role', 'menu');
    menu.setAttribute('aria-label', `Actions for ${fileName}`);
    if (isFolder) {
        menu.append(
            createFileActionButton('Open', false, '', () => {
                currentFolderPath = fileName;
                fileListSignature = '';
                void refreshSyncedFiles();
            }),
            createFileActionButton('Sync now', !canSync, 'Choose an online destination to sync this folder.', () => {
                selectSingleFile(fileName);
                void transferSelectedFiles(false);
            }),
            createFileActionButton('Open Synced Files', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFilesFolder().catch(folderError => {
                    if (recentFileActivity) recentFileActivity.textContent = `Could not open Synced Files: ${folderError}`;
                });
            }),
            createFileActionButton('Rename', !hasWailsGo() || transferInProgress, 'Wait for the current transfer to finish.', () => {
                void renameSingleEntry(fileName, true);
            }),
            createFileActionButton('Download as ZIP', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void saveSingleFileToComputer(fileName);
            }),
            createFileActionButton('Move to archive', transferInProgress, 'Wait for the current transfer to finish.', () => {
                void deleteSingleFolder(fileName);
            }),
        );
    } else {
        menu.append(
            createFileActionButton('Open', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFile(fileName).catch(openError => {
                    if (recentFileActivity) recentFileActivity.textContent = `Could not open ${baseNameOf(fileName)}: ${openError}`;
                });
            }),
            createFileActionButton('Sync now', !canSync, 'Choose an online destination to sync this file.', () => {
                selectSingleFile(fileName);
                void transferSelectedFiles(false);
            }),
            createFileActionButton('Fetch from peer', !canFetch, 'Choose one specific online device to fetch this file.', () => {
                selectSingleFile(fileName);
                void pullSingleFile(fileName);
            }),
            createFileActionButton('Rebuild & verify', transferInProgress, 'Wait for the current transfer to finish.', () => {
                selectSingleFile(fileName);
                void reconstructSingleFile(fileName);
            }),
            createFileActionButton('Open Synced Files', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFilesFolder().catch(folderError => {
                    if (recentFileActivity) recentFileActivity.textContent = `Could not open Synced Files: ${folderError}`;
                });
            }),
            createFileActionButton('Rename', !hasWailsGo() || transferInProgress, 'Wait for the current transfer to finish.', () => {
                void renameSingleEntry(fileName, false);
            }),
            createFileActionButton('Save as…', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void saveSingleFileToComputer(fileName);
            }),
            createFileActionButton('Move to archive', transferInProgress, 'Wait for the current transfer to finish.', () => {
                void archiveSingleFile(fileName);
            }),
        );
    }
    document.body.appendChild(menu);
    // Measure the trigger so the menu can open beside it or at the pointer coordinates.
    const buttonBounds = actionButton?.getBoundingClientRect();
    // Measure the menu before positioning it within the viewport.
    const menuBounds = menu.getBoundingClientRect();
    const rawLeft = anchorPoint ? anchorPoint.x : (buttonBounds ? buttonBounds.right - menuBounds.width : 8);
    const rawTop = anchorPoint ? anchorPoint.y : (buttonBounds ? buttonBounds.bottom + 6 : 8);
    menu.style.left = `${Math.max(8, Math.min(rawLeft, window.innerWidth - menuBounds.width - 8))}px`;
    menu.style.top = `${Math.max(8, Math.min(rawTop, window.innerHeight - menuBounds.height - 8))}px`;
    actionButton?.setAttribute('aria-expanded', 'true');
    activeFileActionsMenu = menu;
    activeFileActionsButton = actionButton;
    menu.querySelector<HTMLButtonElement>('.file-actions-item:not(:disabled)')?.focus();
}

// Close the overflow menu when focus moves outside its button and surface.
document.addEventListener('pointerdown', pointerEvent => {
    // Check whether the pointer pressed outside the open action menu.
    const target = pointerEvent.target;
    if (target instanceof Node && !activeFileActionsMenu?.contains(target) && !activeFileActionsButton?.contains(target)) closeFileActionsMenu();
});
document.addEventListener('keydown', keyEvent => { if (keyEvent.key === 'Escape') closeFileActionsMenu(); });

// Rabindra Neupane
// Loads files and sync statuses from Go and re-renders the workspace table only when changed.
async function refreshSyncedFiles() {
    if (!hasWailsGo()) return;
    if (fileListRefreshing) return;
    fileListRefreshing = true;
    // Find the label that reports file listing and refresh errors.
    const fileListStatus = document.getElementById('file-list-status');
    try {
        // Load names and statuses together and fall back to local status if needed.
        const [syncedFiles, fileStatuses] = await Promise.all([
            ListSyncedFiles(),
            GetFileSyncStatuses().catch(() => ({} as Record<string, string>))
        ]);
        allSyncedEntries = syncedFiles;
        if (currentFolderPath && !syncedFiles.some(entry => entry.isDir && entry.name === currentFolderPath)) {
            currentFolderPath = '';
        }
        renderFolderBreadcrumbs();

        // Drop selections whose files disappeared since the last refresh.
        for (const fileName of selectedFileNames) {
            if (!syncedFiles.some(syncedFile => syncedFile.name === fileName)) selectedFileNames.delete(fileName);
        }
        updateFileSelection();
        // Keep the status choices current before filtering the visible file rows.
        renderFileStatusFilter(fileStatuses);

        // Check whether filters require looking beyond the current folder.
        const hasActiveFilter = Boolean(fileSearchTerm || fileStatusFilter || fileDateFilter !== 'all' || fileTypeFilter || fileSizeFilter);
        // Apply the current search and filters to the workspace entries.
        const filteredSyncedFiles = syncedFiles.filter(syncedFile => {
            // Show the current folder by default and search across folders when filters are active.
            if (!hasActiveFilter && parentFolderOf(syncedFile.name) !== currentFolderPath) {
                return false;
            }
            // Use Local only when Go has no saved sync status for this file.
            const syncStatus = fileStatuses[syncedFile.name] || 'Local only';
            // Identify folders separately from files categorized by extension.
            const entryType = syncedFile.isDir ? 'folder' : fileCategory(syncedFile.name);
            return syncedFile.name.toLocaleLowerCase().includes(fileSearchTerm)
                && (!fileStatusFilter || syncStatus === fileStatusFilter)
                && matchesModifiedDate(syncedFile.modified)
                && (!fileTypeFilter || entryType === fileTypeFilter)
                && matchesFileSize(syncedFile.size);
        });
        // Compare the data and filter settings before rebuilding the table.
        const tableSignature = JSON.stringify({ syncedFiles, fileStatuses, currentFolderPath, currentChunkSizeBytes, fileSearchTerm, fileStatusFilter, fileDateFilter, fileTypeFilter, fileSizeFilter, customDateStart: fileDateStartInput?.value, customDateEnd: fileDateEndInput?.value });
        if (tableSignature !== fileListSignature) {
            // Find the table body that receives the filtered rows.
            const fileTableBody = document.getElementById('synced-file-list');
            if (!fileTableBody) return;
            closeFileActionsMenu();
            fileTableBody.replaceChildren();
            // Build the table rows from the filtered entries.
            for (const syncedFile of filteredSyncedFiles) {
                // Use the entry type to choose the folder or file row behavior.
                const isFolder = Boolean(syncedFile.isDir);
                // Create one table row for this workspace entry.
                const fileRow = document.createElement('tr');
                fileRow.dataset.entryName = syncedFile.name;
                if (isFolder) {
                    fileRow.classList.add('is-folder-row');
                    fileRow.dataset.folderPath = syncedFile.name;
                }

                if (isFolder) {
                    fileRow.addEventListener('dragover', dragEvent => {
                        // Allow dragging over a folder only when it is a valid destination.
                        if (!canDropOntoFolder(draggedEntryPaths, syncedFile.name)) return;
                        dragEvent.preventDefault();
                        fileRow.classList.add('is-drop-target');
                    });
                    fileRow.addEventListener('dragleave', () => {
                        fileRow.classList.remove('is-drop-target');
                    });
                    fileRow.addEventListener('drop', dragEvent => {
                        dragEvent.preventDefault();
                        fileRow.classList.remove('is-drop-target');
                        // Recover the dragged path from the browser when needed.
                        const fallbackPath = dragEvent.dataTransfer?.getData('text/plain') || '';
                        // Use every dragged selection when moving into this folder.
                        const pathsToMove = draggedEntryPaths.length > 0 ? [...draggedEntryPaths] : (fallbackPath ? [fallbackPath] : []);
                        draggedEntryPaths = [];
                        if (pathsToMove.length > 0) void moveEntriesIntoFolder(pathsToMove, syncedFile.name);
                    });
                }

                // Reserve the first cell for the selection control.
                const checkboxCell = document.createElement('td');
                // Reserve the file name cell for the label and drag handle.
                const nameCell = document.createElement('td');
                nameCell.draggable = selectedFileNames.has(syncedFile.name);
                nameCell.className = 'file-name-cell';
                nameCell.addEventListener('dragstart', dragEvent => {
                    endLeftDragSelection();
                    draggedEntryPaths = selectedFileNames.has(syncedFile.name) && selectedFileNames.size > 1
                        ? [...selectedFileNames]
                        : [syncedFile.name];
                    dragEvent.dataTransfer?.setData('text/plain', syncedFile.name);
                    if (dragEvent.dataTransfer) dragEvent.dataTransfer.effectAllowed = 'move';
                    document.querySelectorAll<HTMLTableRowElement>('#synced-file-list tr').forEach(row => {
                        // Find the row checkbox to display whether the drag selected it.
                        const checkbox = row.querySelector<HTMLInputElement>('input[type="checkbox"]');
                        if (checkbox && draggedEntryPaths.includes(checkbox.value)) {
                            row.classList.add('is-dragging');
                        }
                    });
                });
                nameCell.addEventListener('dragend', () => {
                    draggedEntryPaths = [];
                    document.querySelectorAll('#synced-file-list tr.is-dragging').forEach(row => {
                        row.classList.remove('is-dragging');
                    });
                });

                // Create the native input that selects this workspace entry.
                const fileCheckbox = document.createElement('input');
                fileCheckbox.type = 'checkbox';
                fileCheckbox.name = 'sync-file';
                fileCheckbox.value = syncedFile.name;
                fileCheckbox.checked = selectedFileNames.has(syncedFile.name);
                fileRow.classList.toggle('selected-file', fileCheckbox.checked);
                // Keep the row checkbox and shared selection in sync.
                const toggleSelection = (isChecked: boolean) => {
                    if (isChecked) selectedFileNames.add(syncedFile.name);
                    else selectedFileNames.delete(syncedFile.name);
                    selectionSource = 'Synced Files';
                    updateFileSelection();
                };
                fileRow.addEventListener('mousedown', mouseEvent => {
                    if (mouseEvent.button !== 0) return;
                    // Read where the drag started so row actions can handle their own clicks.
                    const target = mouseEvent.target as HTMLElement | null;
                    if (target === fileCheckbox || target?.closest('.file-actions-trigger')) {
                        return;
                    }
                    if (target?.closest('.file-name-cell') && selectedFileNames.has(syncedFile.name)) {
                        return;
                    }
                    mouseEvent.preventDefault();
                    suppressNextRowClick = false;
                    leftDragSelecting = true;
                    leftDragTargetChecked = !selectedFileNames.has(syncedFile.name);
                    leftDragAnchorName = syncedFile.name;
                    leftDragActivated = false;
                    document.getElementById('synced-file-list')?.classList.add('is-left-selecting');
                });
                fileCheckbox.addEventListener('change', () => {
                    toggleSelection(fileCheckbox.checked);
                });
                checkboxCell.addEventListener('click', clickEvent => {
                    if (clickEvent.target === fileCheckbox) return;
                    if (suppressNextRowClick) {
                        suppressNextRowClick = false;
                        return;
                    }
                    toggleSelection(!selectedFileNames.has(syncedFile.name));
                });

                // Show full paths in filtered results to distinguish similar names.
                const displayLabel = hasActiveFilter ? syncedFile.name : baseNameOf(syncedFile.name);
                if (isFolder) {
                    // Let the user open this folder from its name.
                    const folderButton = document.createElement('button');
                    folderButton.type = 'button';
                    folderButton.className = 'folder-name-button';
                    folderButton.title = 'Click to select, double-click to open';
                    folderButton.append(
                        createLucideIcon(Folder, { size: 15 }),
                        document.createTextNode(displayLabel),
                    );
                    folderButton.addEventListener('click', () => {
                        if (suppressNextRowClick) {
                            suppressNextRowClick = false;
                            return;
                        }
                        toggleSelection(!selectedFileNames.has(syncedFile.name));
                    });
                    fileRow.addEventListener('dblclick', dblClickEvent => {
                        if (dblClickEvent.target === fileCheckbox) return;
                        currentFolderPath = syncedFile.name;
                        fileListSignature = '';
                        void refreshSyncedFiles();
                    });
                    nameCell.appendChild(folderButton);
                } else {
                    nameCell.textContent = displayLabel;
                    nameCell.title = 'Click to select, double-click to open';
                    nameCell.addEventListener('click', () => {
                        if (suppressNextRowClick) {
                            suppressNextRowClick = false;
                            return;
                        }
                        toggleSelection(!selectedFileNames.has(syncedFile.name));
                    });
                    nameCell.addEventListener('dblclick', () => {
                        void OpenSyncedFile(syncedFile.name).catch(openError => {
                            if (recentFileActivity) recentFileActivity.textContent = `Could not open ${syncedFile.name}: ${openError}`;
                        });
                    });
                }

                checkboxCell.appendChild(fileCheckbox);
                fileRow.appendChild(checkboxCell);
                fileRow.appendChild(nameCell);

                // Use Local only as the row's default status.
                const syncStatus = fileStatuses[syncedFile.name] || 'Local only';
                // Format the file's byte count for the table.
                const sizeText = formatFileSize(syncedFile.size);
                const chunkSizeText = isFolder ? '—' : formatChunkSize(syncedFile.lastSyncChunkSize);
                // Show the file's status, size, modified time, and last sync chunk size in separate cells.
                for (const [columnIndex, cellText] of [syncStatus, sizeText, formatModifiedTime(syncedFile.modified), chunkSizeText].entries()) {
                    // Create a cell for this column value.
                    const tableCell = document.createElement('td');
                    if (columnIndex === 0) {
                        // Render sync status as a badge separate from ordinary text.
                        const statusBadge = document.createElement('span');
                        statusBadge.className = `status-pill file-status-${syncStatus.toLowerCase().replace(/\s+/g, '-')}`;
                        statusBadge.textContent = cellText;
                        tableCell.appendChild(statusBadge);
                    } else {
                        tableCell.textContent = cellText;
                    }
                    fileRow.appendChild(tableCell);
                }
                fileRow.addEventListener('contextmenu', contextEvent => {
                    contextEvent.preventDefault();
                    contextEvent.stopPropagation();
                    if (!selectedFileNames.has(syncedFile.name)) {
                        selectSingleFile(syncedFile.name);
                    }
                    openFileActionsMenu(null, syncedFile.name, isFolder, {
                        x: contextEvent.clientX,
                        y: contextEvent.clientY,
                    });
                });
                fileTableBody.appendChild(fileRow);
            }
            // Explain an empty filtered result without treating the workspace itself as empty.
            if (filteredSyncedFiles.length === 0 && (syncedFiles.length > 0 || currentFolderPath !== '')) {
                // Add a result row when the current filters hide every entry.
                const noMatchesRow = document.createElement('tr');
                // Create the cell that explains that no files matched.
                const noMatchesCell = document.createElement('td');
                noMatchesCell.colSpan = 7;
                noMatchesCell.className = 'file-filter-empty';
                noMatchesCell.textContent = hasActiveFilter
                    ? 'No files match the current search and filter.'
                    : 'This folder is empty. Drag files here or add files/folders.';
                noMatchesRow.appendChild(noMatchesCell);
                fileTableBody.appendChild(noMatchesRow);
            }
            sizeFileList();
            fileListSignature = tableSignature;
        }
        // Find the viewport to hide when showing the empty workspace.
        const tableScroll = document.getElementById('file-table-scroll');
        // Find the message shown when the workspace contains no files.
        const emptyState = document.getElementById('file-empty-state');
        // Show the empty workspace only at the root when there are no entries.
        const showEmptyState = syncedFiles.length === 0 && currentFolderPath === '';
        if (tableScroll) tableScroll.hidden = showEmptyState;
        if (emptyState) emptyState.hidden = !showEmptyState;
        if (fileListStatus) {
            fileListStatus.textContent = hasActiveFilter && syncedFiles.length
                ? `${filteredSyncedFiles.length} of ${syncedFiles.length} item(s) shown`
                : filteredSyncedFiles.length
                    ? `${filteredSyncedFiles.length} item(s) in ${currentFolderPath || 'Synced Files'}`
                    : '0 items in Synced Files';
        }
    } catch (fileListError) {
        if (fileListStatus) fileListStatus.textContent = `Cannot load Synced Files: ${fileListError}`;
    } finally {
        fileListRefreshing = false;
    }
}

// Filter the visible file rows immediately while preserving the existing selected files.
fileSearchInput?.addEventListener('input', () => {
    fileSearchTerm = fileSearchInput.value.trim().toLocaleLowerCase();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Apply a selected status filter without changing the currently selected files.
fileStatusFilterInput?.addEventListener('change', () => {
    fileStatusFilter = fileStatusFilterInput.value;
    updateFileFilterSummary();
    syncAllFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Apply a local-time modified-date range without changing the selected files.
fileDateFilterInput?.addEventListener('change', () => {
    fileDateFilter = fileDateFilterInput.value;
    if (customDateRange) customDateRange.hidden = fileDateFilter !== 'custom';
    updateFileFilterSummary();
    syncAllFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Apply extension-based categories without examining or modifying file contents.
fileTypeFilterInput?.addEventListener('change', () => {
    fileTypeFilter = fileTypeFilterInput.value;
    updateFileFilterSummary();
    syncAllFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Apply the selected byte range to the visible file list.
fileSizeFilterInput?.addEventListener('change', () => {
    fileSizeFilter = fileSizeFilterInput.value;
    updateFileFilterSummary();
    syncAllFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Refilter after either custom-range boundary changes.
for (const dateInput of [fileDateStartInput, fileDateEndInput]) {
    dateInput?.addEventListener('change', () => {
        fileListSignature = '';
        void refreshSyncedFiles();
    });
}

// Keep the redraw callbacks for the custom filter controls.
const filterDropdownSyncCallbacks: (() => void)[] = [];

// Refresh all custom filters after their native values change.
function syncAllFilterDropdowns() {
    // Run each filter's redraw callback.
    for (const syncCallback of filterDropdownSyncCallbacks) syncCallback();
}

// Close every filter dropdown except the one being opened.
function closeAllFilterDropdowns(exceptWrapper?: HTMLElement) {
    // Keep the requested dropdown open while dismissing the others.
    document.querySelectorAll<HTMLElement>('.filter-dropdown.is-open').forEach(dropdown => {
        if (dropdown !== exceptWrapper) dropdown.classList.remove('is-open');
    });
}

// Replaces native OS select popups with compact dark dropdowns capped at 3 visible options with scroll.
function setupFilterDropdown(selectElement: HTMLSelectElement | null) {
    if (!selectElement || !selectElement.parentElement) return;
    // Create a wrapper for the filter trigger and options.
    const wrapper = document.createElement('div');
    wrapper.className = 'filter-dropdown';

    // Use a native button to open the custom filter list.
    const trigger = document.createElement('button');
    trigger.type = 'button';
    trigger.className = 'filter-dropdown-trigger';
    trigger.setAttribute('aria-haspopup', 'listbox');
    trigger.setAttribute('aria-expanded', 'false');

    // Create the label that mirrors the selected option.
    const triggerLabel = document.createElement('span');
    triggerLabel.className = 'filter-dropdown-label';
    // Add the dropdown arrow to the trigger.
    const triggerChevron = createLucideIcon(ChevronDown, { size: 14 });
    trigger.append(triggerLabel, triggerChevron);

    // Create the list of choices shown by the custom filter.
    const menu = document.createElement('div');
    menu.className = 'filter-dropdown-menu';
    menu.setAttribute('role', 'listbox');

    // Rebuild the custom choices when the native select changes.
    const renderOptions = () => {
        // Read the selected label or fall back to the first choice.
        const selectedOption = selectElement.selectedOptions[0] ?? selectElement.options[0];
        triggerLabel.textContent = selectedOption?.textContent ?? '';
        menu.replaceChildren();
        // Build the visible choices from the native select options.
        for (const option of Array.from(selectElement.options)) {
            // Create an actionable row for each available filter option.
            const optionButton = document.createElement('button');
            optionButton.type = 'button';
            optionButton.className = 'filter-dropdown-option';
            optionButton.setAttribute('role', 'option');
            // Highlight the option that matches the current native value.
            const isSelected = option.value === selectElement.value;
            optionButton.classList.toggle('is-selected', isSelected);
            optionButton.setAttribute('aria-selected', String(isSelected));
            optionButton.textContent = option.textContent ?? '';
            optionButton.addEventListener('click', clickEvent => {
                clickEvent.preventDefault();
                clickEvent.stopPropagation();
                selectElement.value = option.value;
                wrapper.classList.remove('is-open');
                trigger.setAttribute('aria-expanded', 'false');
                selectElement.dispatchEvent(new Event('change', { bubbles: true }));
                renderOptions();
            });
            menu.appendChild(optionButton);
        }
    };

    trigger.addEventListener('click', clickEvent => {
        clickEvent.preventDefault();
        clickEvent.stopPropagation();
        // Decide whether this click should open or close the list.
        const willOpen = !wrapper.classList.contains('is-open');
        closeAllFilterDropdowns(wrapper);
        wrapper.classList.toggle('is-open', willOpen);
        trigger.setAttribute('aria-expanded', String(willOpen));
        if (willOpen) {
            renderOptions();
        }
    });

    selectElement.classList.add('filter-native-select');
    selectElement.tabIndex = -1;
    selectElement.setAttribute('aria-hidden', 'true');
    selectElement.parentElement.insertBefore(wrapper, selectElement);
    wrapper.append(trigger, menu, selectElement);

    // Redraw the custom choices when the available statuses change.
    const optionObserver = new MutationObserver(renderOptions);
    optionObserver.observe(selectElement, { childList: true });
    selectElement.addEventListener('change', renderOptions);
    filterDropdownSyncCallbacks.push(renderOptions);
    renderOptions();
}

// Attach the custom dropdown to each available filter.
for (const selectElement of [fileStatusFilterInput, fileTypeFilterInput, fileDateFilterInput, fileSizeFilterInput]) {
    setupFilterDropdown(selectElement);
}

document.addEventListener('pointerdown', pointerEvent => {
    // Check whether the pointer pressed outside the filter dropdowns.
    const target = pointerEvent.target as Node | null;
    if (!target || !(target as Element).closest?.('.filter-dropdown')) {
        closeAllFilterDropdowns();
    }
});

document.getElementById('clear-filters-button')?.addEventListener('click', () => {
    if (fileStatusFilterInput) fileStatusFilterInput.value = '';
    fileStatusFilter = '';
    if (fileTypeFilterInput) fileTypeFilterInput.value = '';
    fileTypeFilter = '';
    if (fileDateFilterInput) fileDateFilterInput.value = 'all';
    fileDateFilter = 'all';
    if (fileDateStartInput) fileDateStartInput.value = '';
    if (fileDateEndInput) fileDateEndInput.value = '';
    if (customDateRange) customDateRange.hidden = true;
    if (fileSizeFilterInput) fileSizeFilterInput.value = '';
    fileSizeFilter = '';
    syncAllFilterDropdowns();
    updateFileFilterSummary();
    syncAllFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Collapse the file filter popover when clicking outside or pressing Escape.
document.addEventListener('pointerdown', (pointerEvent) => {
    if (!fileFilterMenu?.open) return;
    if (!(pointerEvent.target instanceof Node) || !fileFilterMenu.contains(pointerEvent.target)) {
        fileFilterMenu.open = false;
        fileFilterMenu.removeAttribute('open');
    }
});

document.addEventListener('keydown', (keyEvent) => {
    if (keyEvent.key === 'Escape' && fileFilterMenu?.open) {
        fileFilterMenu.open = false;
        fileFilterMenu.removeAttribute('open');
    }
});

// Reload the file list on demand and show a compact in-progress control state.
refreshFilesButton?.addEventListener('click', async () => {
    // Record the start time so refresh feedback is visible.
    const refreshStartedAt = performance.now();
    // Find the label that shows the file list refresh result.
    const fileListStatus = document.getElementById('file-list-status');
    // Close the filter menu so the refreshed file list is fully visible.
    if (fileFilterMenu) {
        fileFilterMenu.open = false;
        fileFilterMenu.removeAttribute('open');
    }
    refreshFilesButton.disabled = true;
    refreshFilesButton.classList.add('is-refreshing');
    refreshFilesButton.setAttribute('aria-busy', 'true');
    if (refreshFilesLabel) refreshFilesLabel.textContent = 'Refreshing…';
    fileDetailsPanel?.classList.add('is-refreshing');
    if (fileRefreshOverlay) fileRefreshOverlay.hidden = false;
    if (fileListStatus) fileListStatus.textContent = 'Refreshing Synced Files folder…';
    // Clear the active filter so refresh restores the complete workspace list.
    if (fileSearchInput) fileSearchInput.value = '';
    fileSearchTerm = '';
    if (fileStatusFilterInput) fileStatusFilterInput.value = '';
    fileStatusFilter = '';
    if (fileDateFilterInput) fileDateFilterInput.value = 'all';
    fileDateFilter = 'all';
    if (fileTypeFilterInput) fileTypeFilterInput.value = '';
    fileTypeFilter = '';
    if (fileSizeFilterInput) fileSizeFilterInput.value = '';
    fileSizeFilter = '';
    if (fileDateStartInput) fileDateStartInput.value = '';
    if (fileDateEndInput) fileDateEndInput.value = '';
    if (customDateRange) customDateRange.hidden = true;
    updateFileFilterSummary();
    syncAllFilterDropdowns();
    selectedFileNames.clear();
    updateFileSelection();
    fileListSignature = '';
    try {
        // Yield twice so Windows WebView paints the folder-wide progress state before the Go call returns.
        await new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));
        await refreshSyncedFiles();
        // Keep fast local scans visible long enough for a person to recognize the completed refresh.
        const remainingFeedbackTime = 400 - (performance.now() - refreshStartedAt);
        if (remainingFeedbackTime > 0) await new Promise(resolve => window.setTimeout(resolve, remainingFeedbackTime));
    } finally {
        refreshFilesButton.disabled = false;
        refreshFilesButton.classList.remove('is-refreshing');
        refreshFilesButton.removeAttribute('aria-busy');
        if (refreshFilesLabel) refreshFilesLabel.textContent = 'Refresh';
        fileDetailsPanel?.classList.remove('is-refreshing');
        if (fileRefreshOverlay) fileRefreshOverlay.hidden = true;
    }
});

// Rabindra Neupane
// Opens the native file picker through Go and adds chosen files to Synced Files.
async function addFilesToWorkspace(clickedButton = selectFileButton) {
    if (!clickedButton) return;
    // Find the caption without disturbing the import button's icon.
    const buttonLabelSpan = clickedButton.querySelector('span:last-child');
    // Remember the caption so it can be restored after import.
    const originalButtonLabel = buttonLabelSpan?.textContent ?? 'Add Files';
    // Keep the picker button busy until the import and refresh finish.
    clickedButton.disabled = true;
    if (buttonLabelSpan) buttonLabelSpan.textContent = 'Adding...';
    try {
        // Ask the native picker for files and read the import result.
        const addResult = await ImportSelectedWorkspaceFiles();
        await refreshSyncedFiles();
        if (addResult.names.length) {
            selectedFileNames.clear();
            addResult.names.forEach(fileName => selectedFileNames.add(fileName));
            selectionSource = 'File picker — Synced Files';
            updateFileSelection();
        }
        if (addResult.errors.length && recentFileActivity) recentFileActivity.textContent = addResult.errors.join('\n');
    } catch (fileAddError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot add file: ${fileAddError}`;
    } finally {
        clickedButton.disabled = false;
        if (buttonLabelSpan) buttonLabelSpan.textContent = originalButtonLabel;
    }
}

async function addDroppedFilesToWorkspace(filePaths: string[], targetFolder = currentFolderPath) {
    if (filePaths.length === 0) return;
    try {
        const outcome = await AddDroppedFilesToFolder(filePaths, targetFolder);
        await refreshSyncedFiles();
        if (outcome.names.length) {
            selectedFileNames.clear();
            for (const name of outcome.names) {
                selectedFileNames.add(name);
            }
            selectionSource = 'Dropped items — Synced Files';
            updateFileSelection();
            if (recentFileActivity) {
                const suffix = outcome.names.length === 1 ? '' : 's';
                recentFileActivity.textContent = `${outcome.names.length} item${suffix} added to ${targetFolder || 'Synced Files'}.`;
            }
        }
        if (outcome.errors.length && recentFileActivity) {
            recentFileActivity.textContent = outcome.errors.join('\n');
        }
    } catch (err) {
        if (recentFileActivity) {
            recentFileActivity.textContent = `Cannot add dropped item: ${friendlyTransferError(err)}`;
        }
    }
}

document.getElementById('new-folder-button')?.addEventListener('click', async () => {
    // Ask the user to name the new folder.
    const folderName = await showPromptDialog({
        title: 'New Folder',
        message: 'Enter a name for the new folder:',
        placeholder: 'Folder name',
        confirmLabel: 'Create Folder',
    });
    if (!folderName || !folderName.trim()) return;
    // Trim the name and remove path separators.
    const cleanName = folderName.trim().replace(/[\\/]+/g, '');
    // Place the folder under the current workspace path.
    const relativePath = currentFolderPath ? `${currentFolderPath}/${cleanName}` : cleanName;
    try {
        await CreateSyncFolder(relativePath);
        fileListSignature = '';
        await refreshSyncedFiles();
        if (recentFileActivity) recentFileActivity.textContent = `Created folder ${relativePath}.`;
    } catch (folderError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot create folder: ${folderError}`;
    }
});

document.getElementById('add-folder-button')?.addEventListener('click', async () => {
    // Find the control that imports an existing folder.
    const addFolderBtn = document.getElementById('add-folder-button') as HTMLButtonElement | null;
    // Find the caption shown while a folder is being added.
    const labelSpan = addFolderBtn?.querySelector('span:last-child');
    // Save the normal caption for when the import completes.
    const originalLabel = labelSpan?.textContent ?? 'Add Folder';
    if (addFolderBtn) addFolderBtn.disabled = true;
    if (labelSpan) labelSpan.textContent = 'Adding...';
    try {
        // Ask the native picker for a folder and read the import result.
        const addResult = await ImportSelectedWorkspaceFolder();
        fileListSignature = '';
        await refreshSyncedFiles();
        if (addResult.names.length) {
            selectedFileNames.clear();
            addResult.names.forEach(name => selectedFileNames.add(name));
            selectionSource = 'Folder picker — Synced Files';
            updateFileSelection();
            if (recentFileActivity) recentFileActivity.textContent = `Added folder ${addResult.names.join(', ')} to Synced Files.`;
        }
        if (addResult.errors.length && recentFileActivity) recentFileActivity.textContent = addResult.errors.join('\n');
    } catch (folderAddError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot add folder: ${folderAddError}`;
    } finally {
        if (addFolderBtn) addFolderBtn.disabled = false;
        if (labelSpan) labelSpan.textContent = originalLabel;
    }
});
selectFileButton?.addEventListener('click', () => { void addFilesToWorkspace(); });
document.getElementById('empty-add-files')?.addEventListener('click', clickEvent => {
    void addFilesToWorkspace(clickEvent.currentTarget as HTMLButtonElement);
});
document.getElementById('select-all-files')?.addEventListener('change', changeEvent => {
    // Read whether the select-all control was checked or cleared.
    const allChecked = (changeEvent.currentTarget as HTMLInputElement).checked;
    document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]').forEach(checkboxInput => {
        if (allChecked) selectedFileNames.add(checkboxInput.value);
        else selectedFileNames.delete(checkboxInput.value);
    });
    selectionSource = 'Synced Files';
    updateFileSelection();
});

// Rabindra Neupane
void refreshSyncedFiles();
updateTransferActionAvailability();
// Poll for workspace changes that are not handled by an event.
const fileListTimer = window.setInterval(() => { void refreshSyncedFiles(); }, 2000);
window.addEventListener('beforeunload', () => window.clearInterval(fileListTimer));

///// Nisham Karki
let recentActivites: string[] = [];
// Keep the compact activity feed limited to five updates.
const MAX_RECENT_ACTIVITY_UPDATES = 5;

// Adds one message to the compact sidebar feed and keeps only the five newest updates.
function addRecentActivity(message: string) {
    // Ignore empty messages so the compact feed always contains meaningful status updates.
    const trimmedMessage = message.trim();
    if (!trimmedMessage) return;
    // Put the newest update first and discard the oldest update after the fixed limit.
    recentActivites.unshift(trimmedMessage);
    recentActivites = recentActivites.slice(0, MAX_RECENT_ACTIVITY_UPDATES);
    // Refresh the visible sidebar list unless a transfer is actively writing its own progress.
    if (recentFileActivity && !transferInProgress) recentFileActivity.textContent = recentActivites.join('\n');
}

interface BackendSystemLogEvent {
    level: SystemLogLevel;
    source: string;
    message: string;
}

// Mirror status updates and technical errors from the sidebar feed into the shared Settings log store.
if (recentFileActivity) {
    // Mirror the latest activity message into the session history.
    const activityObserver = new MutationObserver(() => {
        // Read and trim the sidebar activity after its message changes.
        const text = recentFileActivity.textContent?.trim() ?? '';
        if (!text || text === 'No recent activity') return;
        // Inspect the first line to decide how to classify the message.
        const firstLine = text.split('\n')[0] ?? text;
        appendActivityFeedEntry('Workspace', firstLine);
        if (/^(failed|cannot|could not|error)/i.test(firstLine)) {
            appendSystemLog('error', firstLine);
        } else if (/offline|conflict|unavailable|not confirmed/i.test(firstLine)) {
            appendSystemLog('warn', firstLine);
        }
    });
    activityObserver.observe(recentFileActivity, { childList: true, characterData: true, subtree: true });
}

if (transferErrorText) {
    // Watch the transfer details for new diagnostic messages.
    const errorObserver = new MutationObserver(() => {
        // Read the latest technical details before splitting them into log entries.
        const text = transferErrorText.textContent?.trim() ?? '';
        if (!text) return;
        // Record each nonempty diagnostic line as a separate entry.
        for (const line of text.split('\n')) {
            appendSystemLog('error', line);
        }
    });
    errorObserver.observe(transferErrorText, { childList: true, characterData: true, subtree: true });
}

window.addEventListener('error', (errorEvent) => {
    appendSystemLog('error', errorEvent.message || 'Unhandled window error');
});
window.addEventListener('unhandledrejection', (rejectionEvent) => {
    appendSystemLog('error', String(rejectionEvent.reason ?? 'Unhandled promise rejection'));
});

appendSystemLog('info', 'FileSync UI initialized');

if (hasWailsRuntime()) {
    // Import files or folders when dropped onto a folder row or the Synced Files workspace.
    OnFileDrop((dropX, dropY, filePaths) => {
        // Find the element under the native file drop coordinates.
        const dropElement = document.elementFromPoint(dropX, dropY);
        // Look for a folder row to use as the import destination.
        const folderRow = dropElement?.closest<HTMLElement>('[data-folder-path]');
        if (folderRow?.dataset.folderPath !== undefined) {
            void addDroppedFilesToWorkspace(filePaths, folderRow.dataset.folderPath);
            return;
        }
        if (dropElement?.closest('.file-details')) {
            void addDroppedFilesToWorkspace(filePaths, currentFolderPath);
        }
    }, true);

    // Display important backend milestones without exposing secrets or per-chunk noise.
    // Route backend diagnostics to the System Logs view.
    EventsOn('system-log', (logEvent: BackendSystemLogEvent) => {
        // Keep recognized log severities and normalize unfamiliar values.
        const level: SystemLogLevel = ['info', 'warn', 'error'].includes(logEvent.level)
            ? logEvent.level
            : 'info';
        // Trim the source before formatting the diagnostic message.
        const source = logEvent.source?.trim();
        // Trim the log message before checking whether it is empty.
        const message = logEvent.message?.trim();
        if (!message) return;
        appendSystemLog(level, source ? `[${source}] ${message}` : message);
    });

    // Show backend chunk telemetry while a file transfer is running.
    // Update the active transfer card with progress from Go.
    EventsOn('transfer-progress', (progress: TransferProgressEvent) => {
        renderTransferProgress(progress);
        if (progress.phase === 'complete' || progress.phase === 'failed') {
            // Include the chunk counts when logging a completed or failed transfer.
            const label = `${progress.fileName} (${progress.chunksSent}/${progress.totalChunks} chunks)`;
            appendActivityFeedEntry(progress.phase === 'complete' ? 'Transfer' : 'Transfer Error', label);
            if (progress.phase === 'failed') {
                appendSystemLog('error', `Transfer failed: ${label}`);
            }
        }
    });

    // Update the workspace when the file watcher reports a change.
    EventsOn('file-change', (modifiedFile: string) => {
        void refreshSyncedFiles();
        addRecentActivity(modifiedFile);
        appendActivityFeedEntry('Watcher', modifiedFile);
        appendSystemLog('info', `File watcher event: ${modifiedFile}`);
    });

    // Show the verified receiver summary and refresh its workspace.
    EventsOn('file-received', (receiptSummary: string) => {
        void refreshSyncedFiles();
        addRecentActivity(receiptSummary);
        appendActivityFeedEntry('Receive', receiptSummary);
    });

    // Show the final outcome of a background sync.
    EventsOn('auto-sync-result', (autoSyncMessage: string) => {
        void refreshSyncedFiles();
        addRecentActivity(autoSyncMessage);
        appendActivityFeedEntry('Auto-Sync', autoSyncMessage);
        appendSystemLog('info', autoSyncMessage);
    });

    // Make the conflict visible in the activity history.
    EventsOn('conflict-detected', (fileName: string) => {
        appendActivityFeedEntry('Conflict', `Conflict detected for ${fileName}`);
        appendSystemLog('warn', `Synchronization conflict detected for ${fileName}`);
        void refreshSyncedFiles();
    });

    EventsOn('conflict-resolved', (fileName: string) => {
        appendActivityFeedEntry('Conflict', `Resolved conflict for ${fileName}`);
        void refreshSyncedFiles();
    });

    EventsOn('settings-updated', () => {
        void refreshWorkspaceControlsFromSettings();
        void refreshSyncedFiles();
        appendSystemLog('info', 'Workspace settings updated');
    });
}

window.addEventListener('filesync:conflict-resolved', () => {
    void refreshSyncedFiles();
});

window.addEventListener('filesync:settings-updated', () => {
    void refreshWorkspaceControlsFromSettings();
});

// Rabindra Neupane
void refreshRegistration();
// Refresh the registration and peer view every five seconds.
const registrationRefreshTimer = window.setInterval(() => { void refreshRegistration(); }, 5000);
// Update the pairing code countdown every second.
const pairingCountdownTimer = window.setInterval(renderPairingCountdown, 1000);
// Update the pairing lockout countdown every second.
const pairingLockoutTimer = window.setInterval(renderPairingLockout, 1000);
// Update the reconnect countdown every second.
const registrationRetryTimer = window.setInterval(renderRegistrationRetryCountdown, 1000);
window.addEventListener('beforeunload', () => {
    window.clearInterval(registrationRefreshTimer);
    window.clearInterval(pairingCountdownTimer);
    window.clearInterval(pairingLockoutTimer);
    window.clearInterval(registrationRetryTimer);
});

// Santosh Tripathee - sets up the Conflicts button, modal dialog, and toast notice (conflict-panel.ts)
setupConflictPanel();
setupArchivePanel();
setupSettingsPage();
