// Author: Rabindra Neupane

// The main window keeps the workspace, registration controls, and transfer queue in step.
// Wails events notify the view when backend operations change what it displays.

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
const activityViewportQuery = window.matchMedia('(max-width: 720px)');

// placeLiveActivity keeps activity in the sidebar on desktop and in the workspace on compact layouts.
function placeLiveActivity() {
    if (!liveActivityCard || !workspaceActivityAnchor || !localNodeCard) return;
    // Keep the sidebar navigation compact on small screens by moving activity above the transfer dock.
    if (activityViewportQuery.matches) {
        workspaceActivityAnchor.appendChild(liveActivityCard);
        return;
    }
    // Keep the activity feed in the requested sidebar space above the local-node summary.
    localNodeCard.parentElement?.insertBefore(liveActivityCard, localNodeCard);
}

placeLiveActivity();
activityViewportQuery.addEventListener('change', placeLiveActivity);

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
function showDashboardTab(workspaceSelectedTab: DashboardTab) {
    // Update the visible panel and its corresponding tab together.
    for (const [workspaceTabKey, workspaceTabConfiguration] of Object.entries(dashboardTabConfig) as [DashboardTab, typeof dashboardTabConfig[DashboardTab]][]) {
        // Check whether this tab is the one the user selected.
        const workspaceIsActive = workspaceTabKey === workspaceSelectedTab;
        // Find the navigation button to update its selected state.
        const workspaceTabButton = document.getElementById(workspaceTabConfiguration.tabID);
        // Find the panel controlled by the navigation button.
        const currentWorkspacePanel = document.getElementById(workspaceTabConfiguration.panelID);
        if (currentWorkspacePanel) currentWorkspacePanel.hidden = !workspaceIsActive;
        if (workspaceTabButton) {
            // Reflect the tab state in the control’s styling.
            workspaceTabButton.classList.toggle('active-tab', workspaceIsActive);
            workspaceTabButton.setAttribute('aria-selected', String(workspaceIsActive));
        }
    }
    // Read the header labels for the newly active tab.
    const workspaceActiveConfig = dashboardTabConfig[workspaceSelectedTab];
    // Find the workspace heading to display the active view.
    const workspaceTitleElement = document.getElementById('workspace-title');
    if (workspaceTitleElement) workspaceTitleElement.textContent = workspaceActiveConfig.title;
    // Find the subtitle that describes the active workspace.
    const workspaceSubtitleElement = document.getElementById('workspace-subtitle');
    if (workspaceSubtitleElement) workspaceSubtitleElement.textContent = workspaceActiveConfig.subtitle;
}

document.getElementById('sync-dashboard-tab')?.addEventListener('click', () => showDashboardTab('sync'));
document.getElementById('connections-tab')?.addEventListener('click', () => showDashboardTab('connections'));
document.getElementById('open-connections-button')?.addEventListener('click', () => showDashboardTab('connections'));

// Opens Connections and focuses the local node's active role setting without changing it.
function openNodeSettings() {
    // Show the Connections view before locating its role selector.
    showDashboardTab('connections');
    const nodeRoleSelectElement = document.querySelector<HTMLSelectElement>('#node-role-select');
    const nodeRoleSelectorBar = nodeRoleSelectElement?.closest<HTMLElement>('.role-selector-bar');
    // Schedule this update for the next browser frame.
    window.requestAnimationFrame(() => {
        nodeRoleSelectorBar?.scrollIntoView({ behavior: 'smooth', block: 'center' });
        nodeRoleSelectorBar?.classList.add('role-card-target');
        // Move keyboard focus to the node role select.
        nodeRoleSelectElement?.focus({ preventScroll: true });
        window.setTimeout(() => nodeRoleSelectorBar?.classList.remove('role-card-target'), 1400);
    });
}

localNodeCard?.addEventListener('click', openNodeSettings);
// Handle keydown events from the local node card.
localNodeCard?.addEventListener('keydown', (workspaceKeyEvent: KeyboardEvent) => {
    // Support keyboard activation for the shortcut card.
    if (workspaceKeyEvent.key !== 'Enter' && workspaceKeyEvent.key !== ' ') return;
    workspaceKeyEvent.preventDefault();
    openNodeSettings();
});

// Find the splitter used to resize the sidebar.
const sidebarResizeHandle = document.getElementById('sidebar-resize-handle');
// Keep the sidebar wide enough for navigation controls.
const minimumSidebarWidth = 200;
// Leave usable room for the main workspace.
const maximumSidebarWidth = 380;

// Stores the preferred sidebar width so the desktop layout stays familiar after a restart.
function setSidebarWidth(workspaceNextWidth: number) {
    // Clamp the requested width so the navigation remains usable without crowding the workspace.
    const workspaceSidebarWidth = Math.min(maximumSidebarWidth, Math.max(minimumSidebarWidth, Math.round(workspaceNextWidth)));
    document.documentElement.style.setProperty('--sidebar-width', `${workspaceSidebarWidth}px`);
    window.localStorage.setItem('filesync-sidebar-width', String(workspaceSidebarWidth));
}

// Restore a previously selected sidebar width when the desktop window starts.
const savedSidebarWidth = Number(window.localStorage.getItem('filesync-sidebar-width'));
if (Number.isFinite(savedSidebarWidth)) setSidebarWidth(savedSidebarWidth);

sidebarResizeHandle?.addEventListener('pointerdown', workspacePointerEvent => {
    // Ignore resizing on compact layouts where the sidebar becomes a top bar.
    if (window.matchMedia('(max-width: 720px)').matches) return;
    // Track pointer movement until the mouse or finger is released.
    sidebarResizeHandle.setPointerCapture(workspacePointerEvent.pointerId);
    document.body.classList.add('is-resizing-sidebar');
    // Use the pointer position to update the sidebar width during the drag.
    const handleSidebarPointerMove = (sidebarPointerMoveEvent: PointerEvent) => setSidebarWidth(sidebarPointerMoveEvent.clientX);
    // Release the resize listeners when the drag ends.
    const stopResizingSidebar = () => {
        document.body.classList.remove('is-resizing-sidebar');
        sidebarResizeHandle.removeEventListener('pointermove', handleSidebarPointerMove);
        // Release the pointerup listener on the sidebar resize handle.
        sidebarResizeHandle.removeEventListener('pointerup', stopResizingSidebar);
        sidebarResizeHandle.removeEventListener('pointercancel', stopResizingSidebar);
    };
    sidebarResizeHandle.addEventListener('pointermove', handleSidebarPointerMove);
    // Handle pointerup events from the sidebar resize handle.
    sidebarResizeHandle.addEventListener('pointerup', stopResizingSidebar);
    sidebarResizeHandle.addEventListener('pointercancel', stopResizingSidebar);
});

sidebarResizeHandle?.addEventListener('keydown', (workspaceKeyEvent: KeyboardEvent) => {
    // Support precise keyboard resizing for accessibility.
    if (workspaceKeyEvent.key !== 'ArrowLeft' && workspaceKeyEvent.key !== 'ArrowRight') return;
    workspaceKeyEvent.preventDefault();
    // Read the actual sidebar width before calculating a keyboard resize.
    const workspaceCurrentWidth = Number.parseInt(getComputedStyle(document.documentElement).getPropertyValue('--sidebar-width'), 10) || 220;
    setSidebarWidth(workspaceCurrentWidth + (workspaceKeyEvent.key === 'ArrowRight' ? 12 : -12));
});

// Rabindra Neupane
// Scans the local network for a coordinator when the user clicks Find Coordinator.
async function discoverLANCoordinator() {
    // Prevent duplicate discovery requests while a LAN scan is already running.
    if (coordinatorSearchRunning) return;
    coordinatorSearchRunning = true;
    showsDiscoveryResults = true;
    selectedDeviceAddress = null;

    // Replace any previous coordinator results with a searching status.
    const coordinatorSearchResultsElement = document.getElementById('coordinator-search-results');
    if (coordinatorSearchResultsElement) coordinatorSearchResultsElement.textContent = 'Searching for coordinators...';

    const coordinatorDiscoveryButton = document.querySelector<HTMLButtonElement>('#find-coordinator-button');
    if (coordinatorDiscoveryButton) coordinatorDiscoveryButton.disabled = true;

    // Only apply scan results while the discovery view is active.
    try {
        const lanCoordinatorPeers = await DiscoverSyncPeerDevices();
        if (showsDiscoveryResults) {
            // Clients can pair with coordinators from this result list.
            renderRegisteredDevices((lanCoordinatorPeers || []).filter(currentListItem => currentListItem.coordinator));
        }
    } catch (currentOperationError) {
        // Avoid sending an error to the discovery panel after the user leaves it.
        if (showsDiscoveryResults && coordinatorSearchResultsElement) {
            coordinatorSearchResultsElement.textContent = `Coordinator search failed: ${currentOperationError}`;
        }
    } finally {
        // Let the user start a fresh scan after success or failure.
        coordinatorSearchRunning = false;
        if (coordinatorDiscoveryButton) coordinatorDiscoveryButton.disabled = false;
    }
}
document.getElementById('find-coordinator-button')?.addEventListener('click', () => { void discoverLANCoordinator(); });

// Keep the selected destination separate from the local node’s registration.
let selectedDeviceAddress: string | null = null;
let selectedDeviceID: string | null = null;
let showsDiscoveryResults = false;
let coordinatorSearchRunning = false;
// Guard overlapping status refreshes and track edits to the registration form.
let registrationRefreshRunning = false;
let registrationSettingsLoaded = false;
let registrationSettingsEdited = false;
// Store the local node details independently of any peer selected for a transfer.
let localNodeDeviceID = '';
let localNodeDisplayName = '';
let localNodeNetworkAddress = '';
let isLocalCoordinator = false;
// Keep the displayed pairing code and retry countdown tied to their expiry times.
let pairingExpiresAt = 0;
let activePairingCode = '';
let pairingBlockedUntil = 0;
let pairingAttemptsRemaining = 5;
let registrationTabInitialized = false;
let lastRegistrationState = '';
let latestRegisteredDevices: ListedDevice[] = [];
let registrationRetryUntil = 0;
let isRegistryReady = false;
let clientFieldsOpen = false;
let latestRegistrationState = 'not-configured';
let latestCoordinatorAddress = '';
let workspaceLatestDiscoverable = true;

type ListedDevice = { id: string; name: string; ip: string; port: number; online: boolean; lastSeen?: string; coordinator?: boolean };

// Rabindra Neupane
// Formats a device IP and port into a dialable host:port address, bracketing IPv6 addresses.
function listedDeviceAddress(registeredPeerDevice: ListedDevice): string {
    // Wrap IPv6 addresses in brackets before adding the port.
    return registeredPeerDevice.ip.includes(':') ? `[${registeredPeerDevice.ip}]:${registeredPeerDevice.port}` : `${registeredPeerDevice.ip}:${registeredPeerDevice.port}`;
}

// Rabindra Neupane
// Updates the selected target peer (or all online peers) and syncs the choice to Go.
function selectSyncDestination(workspaceSelectedValue: string) {
    // Find the line that shows where the files will be sent.
    const destinationStatusElement = document.getElementById('sync-destination-status');
    if (workspaceSelectedValue === '__all__') {
        // Count all reachable peers except this device.
        const onlinePeerCount = latestRegisteredDevices.filter(registeredPeerDevice => registeredPeerDevice.online && registeredPeerDevice.id !== localNodeDeviceID).length;
        selectedDeviceID = '__all__';
        selectedDeviceAddress = '__all__';
        if (destinationStatusElement) {
            destinationStatusElement.textContent = `Selected: All online peers (${onlinePeerCount})`;
        }
        renderPeerPicker(latestRegisteredDevices);
        updateTransferActions();
        if (autoSyncCheckbox?.checked) void persistAutoSync();
        return;
    }
    // Find the chosen peer only if it is still online.
    const workspaceSelectedDevice = latestRegisteredDevices.find(syncDestinationDevice => syncDestinationDevice.id === workspaceSelectedValue && syncDestinationDevice.online);
    selectedDeviceID = workspaceSelectedDevice?.id ?? null;
    selectedDeviceAddress = workspaceSelectedDevice ? listedDeviceAddress(workspaceSelectedDevice) : null;

    if (destinationStatusElement) {
        // Display the new destination status text without interpreting it as markup.
        destinationStatusElement.textContent = workspaceSelectedDevice
            ? `Selected: ${workspaceSelectedDevice.name || 'Unknown device'} (${selectedDeviceAddress})`
            : 'Choose an online destination.';
    }
    renderPeerPicker(latestRegisteredDevices);
    updateTransferActions();
    if (autoSyncCheckbox?.checked) void persistAutoSync();
}

// Rabindra Neupane
// Refreshes the active sync destination readout when registered device availability changes.
function renderSyncDestinations(syncDestinationsDevices: ListedDevice[]) {
    latestRegisteredDevices = syncDestinationsDevices;
    // Find the destination label to update after refreshing peers.
    const destinationStatusElement = document.getElementById('sync-destination-status');
    if (!destinationStatusElement) return;

    // Offer only reachable peers other than this device.
    const workspaceOnlinePeers = syncDestinationsDevices.filter(registeredPeerDevice => registeredPeerDevice.online && registeredPeerDevice.id !== localNodeDeviceID);
    // Keep the broadcast selection while at least one peer is online.
    if (selectedDeviceID === '__all__' && workspaceOnlinePeers.length > 0) {
        selectedDeviceAddress = '__all__';
        destinationStatusElement.textContent = `Selected: All online peers (${workspaceOnlinePeers.length})`;
        renderPeerPicker(syncDestinationsDevices);
        updateTransferActions();
        return;
    }

    // Look up the previous selection in the refreshed online list.
    const workspaceSelectedDevice = syncDestinationsDevices.find(syncDestinationsDevice => syncDestinationsDevice.id === selectedDeviceID && syncDestinationsDevice.online);
    if (workspaceSelectedDevice) {
        selectedDeviceAddress = listedDeviceAddress(workspaceSelectedDevice);
        destinationStatusElement.textContent = `Selected: ${workspaceSelectedDevice.name || 'Unknown device'} (${selectedDeviceAddress})`;
        renderPeerPicker(syncDestinationsDevices);
        updateTransferActions();
        return;
    }

    selectedDeviceID = null;
    selectedDeviceAddress = null;
    destinationStatusElement.textContent = workspaceOnlinePeers.length > 0
        ? 'No destination selected.'
        : 'No other online devices are available.';
    // Rebuild the destination choices from the current peer list.
    renderPeerPicker(syncDestinationsDevices);
    updateTransferActions();
}

// Rabindra Neupane
// Dismisses the peer selection popover when a destination is chosen.
function closePeerPopover() {
    // Find the open destination popover before dismissing it.
    const workspacePeerPopover = document.getElementById('peer-picker-popover') as (HTMLElement & { hidePopover?: () => void }) | null;
    if (!workspacePeerPopover) return;
    try {
        workspacePeerPopover.hidePopover?.();
    } catch {
        // Ignore when already closed or unsupported.
    }
}

// Rabindra Neupane
// Builds the peer destination picker button and popover option list.
function renderPeerPicker(peerPickerDevices: ListedDevice[]) {
    // Find the button that opens the destination picker.
    const workspacePickerTrigger = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    // Find the list where current destination choices are rendered.
    const workspacePeerPopover = document.getElementById('peer-picker-popover');
    if (!workspacePickerTrigger || !workspacePeerPopover) return;

    // Limit the picker to online destinations other than this device.
    const workspaceOnlinePeers = peerPickerDevices.filter(registeredPeerDevice => registeredPeerDevice.online && registeredPeerDevice.id !== localNodeDeviceID);
    // Match the selected ID to a peer that can still receive files.
    const workspaceChosenDevice = workspaceOnlinePeers.find(peerPickerDevice => peerPickerDevice.id === selectedDeviceID);
    // Describe the current target or prompt the user to pick one.
    const triggerLabelText = selectedDeviceID === '__all__' && workspaceOnlinePeers.length > 0
        ? `All online peers (${workspaceOnlinePeers.length})`
        : workspaceChosenDevice
            ? `${workspaceChosenDevice.name || 'Unknown device'} — ${listedDeviceAddress(workspaceChosenDevice)}`
            : 'Select an online device';

    // Create the text portion of the destination trigger.
    const workspaceLabelSpan = document.createElement('span');
    workspaceLabelSpan.className = 'peer-picker-label';
    workspaceLabelSpan.textContent = triggerLabelText;
    // Create a slot for the dropdown arrow.
    const workspaceChevronSlot = document.createElement('span');
    workspaceChevronSlot.className = 'icon-slot-16 peer-picker-chevron';
    workspaceChevronSlot.appendChild(createLucideIcon(ChevronDown, { size: 15 }));
    // Replace the previous workspace picker trigger contents as a single update.
    workspacePickerTrigger.replaceChildren(workspaceLabelSpan, workspaceChevronSlot);
    workspacePeerPopover.replaceChildren();

    if (workspaceOnlinePeers.length === 0) {
        // Explain why the picker has no destinations.
        const workspaceEmptyNotice = document.createElement('p');
        workspaceEmptyNotice.className = 'muted-text';
        workspaceEmptyNotice.textContent = 'No online peers are available.';
        // Place the workspace empty notice inside the workspace peer popover.
        workspacePeerPopover.appendChild(workspaceEmptyNotice);
        return;
    }

    if (workspaceOnlinePeers.length > 1) {
        // Add a single option that targets every online peer.
        const allPeersOption = document.createElement('button');
        allPeersOption.type = 'button';
        allPeersOption.className = 'peer-option';
        // Reflect the is selected state in the control’s styling.
        allPeersOption.classList.toggle('is-selected', selectedDeviceID === '__all__');
        allPeersOption.setAttribute('role', 'option');
        allPeersOption.setAttribute('aria-selected', String(selectedDeviceID === '__all__'));
        // Add an availability indicator to the broadcast option.
        const workspaceStatusDot = document.createElement('span');
        workspaceStatusDot.className = 'peer-dot';
        // Group the broadcast label and its supporting text.
        const workspaceOptionCopy = document.createElement('span');
        // Name the option that sends to all available peers.
        const workspaceOptionTitle = document.createElement('strong');
        workspaceOptionTitle.textContent = `All online peers (${workspaceOnlinePeers.length})`;
        // Explain that broadcast sends the files to every connected device.
        const workspaceOptionDescription = document.createElement('small');
        workspaceOptionDescription.textContent = 'Sync selected files to every connected device';
        workspaceOptionCopy.append(workspaceOptionTitle, workspaceOptionDescription);
        // Place the workspace status dot inside the all peers option.
        allPeersOption.append(workspaceStatusDot, workspaceOptionCopy);
        allPeersOption.addEventListener('click', () => {
            selectSyncDestination(selectedDeviceID === '__all__' ? '' : '__all__');
            closePeerPopover();
        });
        // Place the all peers option inside the workspace peer popover.
        workspacePeerPopover.appendChild(allPeersOption);
    }

    // Add a destination option for each online peer.
    for (const workspacePeerDevice of workspaceOnlinePeers) {
        // Create a selectable option for this peer.
        const workspacePeerOption = document.createElement('button');
        workspacePeerOption.type = 'button';
        workspacePeerOption.className = 'peer-option';
        // Reflect the is selected state in the control’s styling.
        workspacePeerOption.classList.toggle('is-selected', workspacePeerDevice.id === selectedDeviceID);
        workspacePeerOption.setAttribute('role', 'option');
        workspacePeerOption.setAttribute('aria-selected', String(workspacePeerDevice.id === selectedDeviceID));
        // Add an online indicator for the reachable peer.
        const selectedStatusDot = document.createElement('span');
        selectedStatusDot.className = 'peer-dot';
        // Group the peer's name and address in the picker.
        const selectedOptionCopy = document.createElement('span');
        // Show the peer name first so users can identify their device.
        const workspaceDeviceTitle = document.createElement('strong');
        workspaceDeviceTitle.textContent = workspacePeerDevice.name || 'Unknown device';
        // Show the address and role as secondary information.
        const workspaceAddressDetail = document.createElement('small');
        workspaceAddressDetail.textContent = `${listedDeviceAddress(workspacePeerDevice)}${workspacePeerDevice.coordinator ? ' · Coordinator' : ''}`;
        selectedOptionCopy.append(workspaceDeviceTitle, workspaceAddressDetail);
        workspacePeerOption.append(selectedStatusDot, selectedOptionCopy);
        workspacePeerOption.addEventListener('click', () => {
            selectSyncDestination(workspacePeerDevice.id === selectedDeviceID ? '' : workspacePeerDevice.id);
            closePeerPopover();
        });
        // Place the workspace peer option inside the workspace peer popover.
        workspacePeerPopover.appendChild(workspacePeerOption);
    }
}

document.getElementById('peer-picker-popover')?.addEventListener('toggle', toggleEventSource => {
    // Find the trigger so its expanded state follows the popover.
    const workspacePickerTrigger = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    // Read the popover's reported state after it opens or closes.
    const popoverToggleEvent = toggleEventSource as ToggleEvent;
    workspacePickerTrigger?.setAttribute('aria-expanded', String(popoverToggleEvent.newState === 'open'));
});

// Rabindra Neupane
// Formats an ISO timestamp into a short readable date and time for device tooltips.
function formatLastSeen(workspaceLastSeen: string): string {
    const lastSeenDt = new Date(workspaceLastSeen);
    if (Number.isNaN(lastSeenDt.getTime())) return workspaceLastSeen;
    return new Intl.DateTimeFormat(undefined, {
        year: 'numeric',
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
        second: '2-digit',
        timeZoneName: 'short',
    }).format(lastSeenDt);
}

// Find the scroll area and keep three complete registered device cards in view.
const registeredDeviceList = document.getElementById('connected-devices');
const registeredListObserver = new ResizeObserver(sizeDeviceList);
window.addEventListener('beforeunload', () => registeredListObserver.disconnect());

// Measure complete cards, including any wrapped details and coordinator controls.
function sizeDeviceList() {
    if (!registeredDeviceList) return;

    // Leave short lists at their natural height.
    const deviceListDevices = registeredDeviceList.children;
    const workspaceHasOverflow = deviceListDevices.length > 3;
    registeredDeviceList.tabIndex = workspaceHasOverflow ? 0 : -1;
    if (!workspaceHasOverflow) {
        registeredDeviceList.style.maxHeight = '';
        return;
    }
    if (registeredDeviceList.clientWidth === 0) return;

    // Add the current scroll position so the cap stays fixed when the user scrolls.
    const thirdCardBottom = deviceListDevices[2].getBoundingClientRect().bottom;
    const workspaceListTop = registeredDeviceList.getBoundingClientRect().top;
    const workspaceVisibleHeight = thirdCardBottom - workspaceListTop + registeredDeviceList.scrollTop;
    registeredDeviceList.style.maxHeight = `${Math.ceil(workspaceVisibleHeight)}px`;
}

// Measure new cards after a refresh and watch for layout changes.
function observeDeviceList() {
    if (!registeredDeviceList) return;
    registeredListObserver.disconnect();
    registeredListObserver.observe(registeredDeviceList);
    for (const registeredPeerDevice of Array.from(registeredDeviceList.children).slice(0, 3)) {
        registeredListObserver.observe(registeredPeerDevice);
    }
    sizeDeviceList();
}

// Rabindra Neupane
// Renders discovered coordinators or registered peer cards in the Connections tab.
function renderRegisteredDevices(registeredDevicesDevices: ListedDevice[]) {
    // Send discovery results and registered peers to separate lists.
    const workspaceContainerID = showsDiscoveryResults ? 'coordinator-search-results' : 'connected-devices';
    // Find the list corresponding to discovery or registered devices.
    const workspaceDevicesContainer = document.getElementById(workspaceContainerID);
    if (!workspaceDevicesContainer) return;
    // Keep the scroll position when refreshing the registered list.
    const previousScrollTop = workspaceDevicesContainer.scrollTop;
    workspaceDevicesContainer.replaceChildren();
    // Hide this device and list online peers before offline ones.
    const workspacePeerDevices = registeredDevicesDevices
        .filter(registeredPeerDevice => !localNodeDeviceID || registeredPeerDevice.id !== localNodeDeviceID)
        .sort((workspaceFirstDevice, workspaceSecondDevice) => Number(workspaceSecondDevice.online) - Number(workspaceFirstDevice.online));
    if (workspacePeerDevices.length === 0) {
        if (!showsDiscoveryResults) renderSyncDestinations([]);
        // Display the new workspace devices text without interpreting it as markup.
        workspaceDevicesContainer.textContent = showsDiscoveryResults ? 'No coordinator found. Start one on another computer or enter its address manually.' : 'No other registered devices yet.';
        if (!showsDiscoveryResults) observeDeviceList();
        return;
    }
    // Render a device card for each peer in the current list.
    for (const workspacePeerDevice of workspacePeerDevices) {
        // Format the network endpoint for this device.
        const workspaceDeviceAddress = listedDeviceAddress(workspacePeerDevice);
        // Keep discovered coordinators clickable so clients can choose where to pair.
        const registeredDevicesTooltip = workspacePeerDevice.lastSeen ? `Last seen: ${formatLastSeen(workspacePeerDevice.lastSeen)}\nDevice ID: ${workspacePeerDevice.id}` : '';
        if (showsDiscoveryResults) {
            const workspaceDeviceButton = document.createElement('button');
            workspaceDeviceButton.type = 'button';
            workspaceDeviceButton.className = 'device';
            // Update whether the workspace device button can accept input.
            workspaceDeviceButton.disabled = !workspacePeerDevice.online;
            if (registeredDevicesTooltip) workspaceDeviceButton.title = registeredDevicesTooltip;
            appendDetailRows(workspaceDeviceButton, [
                ['Coordinator', workspacePeerDevice.name || 'Unknown device'],
                ['Address', workspaceDeviceAddress],
                ['Status', 'Available — click to select']
            ]);
            // Handle click events from the workspace device button.
            workspaceDeviceButton.addEventListener('click', () => {
                const nodeRoleSelectElement = document.querySelector<HTMLSelectElement>('#node-role-select');
                // Find the address field to fill with this discovery result.
                const coordinatorAddressInput = document.querySelector<HTMLInputElement>('#coordinator-address');
                if (!nodeRoleSelectElement || !coordinatorAddressInput) return;
                nodeRoleSelectElement.value = 'client';
                // Update whether the coordinator address input can accept input.
                coordinatorAddressInput.disabled = false;
                coordinatorAddressInput.value = workspaceDeviceAddress;
                clientFieldsOpen = true;
                registrationSettingsEdited = true;
                // Show the pairing actions available to the current device role.
                updatePairingControls(false);
                const pairingCodeField = document.querySelector<HTMLInputElement>('#pairing-code');
                pairingCodeField?.focus();
                // Find where to prompt the user to finish connecting.
                const registrationStatusElement = document.getElementById('registration-status');
                if (registrationStatusElement) registrationStatusElement.textContent = 'Coordinator selected. Enter its pairing code and click Connect.';
            });
            workspaceDevicesContainer.appendChild(workspaceDeviceButton);
            continue;
        }
        // Show registered peers as information cards. The workspace picker sets the sync destination.
        const workspaceDeviceCard = document.createElement('div');
        workspaceDeviceCard.className = 'registered-device-card';
        // Shade offline peers while keeping their details and management action available.
        workspaceDeviceCard.classList.toggle('is-offline', !workspacePeerDevice.online);
        if (registeredDevicesTooltip) workspaceDeviceCard.title = registeredDevicesTooltip;
        appendDetailRows(workspaceDeviceCard, [
            ['Device name', workspacePeerDevice.name || 'Unknown device'],
            ['Device ID', workspacePeerDevice.id || 'Not assigned'],
            ['Address', workspaceDeviceAddress],
            ['Status', workspacePeerDevice.online ? 'Online' : 'Offline'],
            ['Role', workspacePeerDevice.coordinator ? 'Coordinator' : 'Client']
        ]);
        // Group the registered device card and its management actions.
        const workspaceDeviceEntry = document.createElement('div');
        workspaceDeviceEntry.className = 'device-entry';
        workspaceDeviceEntry.appendChild(workspaceDeviceCard);
        if (isLocalCoordinator && !workspacePeerDevice.coordinator) {
            // Create the action that revokes this peer's registration.
            const workspaceRemoveButton = document.createElement('button');
            workspaceRemoveButton.type = 'button';
            workspaceRemoveButton.className = 'remove-device-button';
            workspaceRemoveButton.append(createLucideIcon(Trash2, { size: 13 }), document.createTextNode('Remove device'));
            // Handle click events from the workspace remove button.
            workspaceRemoveButton.addEventListener('click', async () => {
                const registeredDevicesConfirmed = await showConfirmDialog({
                    title: 'Remove Registered Device?',
                    message: `Remove ${workspacePeerDevice.name || 'this device'} from the coordinator? It will need a new pairing code to reconnect.`,
                    confirmLabel: 'Remove Device',
                    variant: 'danger',
                });
                if (!registeredDevicesConfirmed) return;
                // Update whether the workspace remove button can accept input.
                workspaceRemoveButton.disabled = true;
                try {
                    await RemoveRegisteredDevice(workspacePeerDevice.id);
                    if (selectedDeviceID === workspacePeerDevice.id) {
                        selectedDeviceID = null;
                        selectedDeviceAddress = null;
                    }
                    // Reload status from the backend so the view reflects the current connection.
                    await refreshRegistrationStatus();
                } catch (workspaceRemovalError) {
                    showToast({ title: 'Cannot remove device', message: String(workspaceRemovalError), variant: 'error' });
                    // Update whether the workspace remove button can accept input.
                    workspaceRemoveButton.disabled = false;
                }
            });
            workspaceDeviceEntry.appendChild(workspaceRemoveButton);
        }
        workspaceDevicesContainer.appendChild(workspaceDeviceEntry);
    }
    if (!showsDiscoveryResults) {
        // Measure the new cards before restoring the list's position.
        observeDeviceList();
        workspaceDevicesContainer.scrollTop = previousScrollTop;
        renderSyncDestinations(workspacePeerDevices);
    }
}

// Rabindra Neupane
// Renders label/value metadata pairs inside a device or registration card.
function appendDetailRows(currentViewContainer: HTMLElement, detailRowsPairs: string[][]) {
    currentViewContainer.replaceChildren();
    for (const [currentLookupKey, detailRowsVal] of detailRowsPairs) {
        // Build the line before inserting it into the page.
        const createElementLine = document.createElement('div');
        createElementLine.className = 'registration-detail-row';

        const workspaceKeyEl = document.createElement('span');
        workspaceKeyEl.className = 'registration-detail-label';
        workspaceKeyEl.textContent = `${currentLookupKey}:`;

        const workspaceValEl = document.createElement('span');
        workspaceValEl.className = 'registration-detail-value';
        workspaceValEl.textContent = detailRowsVal;

        // Place the workspace key inside the line.
        createElementLine.append(workspaceKeyEl, workspaceValEl);
        currentViewContainer.appendChild(createElementLine);
    }
}

// Identifies local startup failures before looking for remote connection errors.
function matchesStartupFailure(workspaceConnectionError: unknown): boolean {
    // Go prefixes database and registry initialization errors with this marker.
    return String(workspaceConnectionError ?? '').includes('local registration startup failed:');
}

// Rabindra Neupane
// Turns raw coordinator/TLS error strings into plain guidance for the user.
function friendlyConnectionError(workspaceConnectionError: unknown): string {
    // A local startup failure prevents both roles from connecting.
    if (matchesStartupFailure(workspaceConnectionError)) {
        return 'FileSync could not start registration on this device. Open Technical details for the cause.';
    }
    // Normalize error text before matching known connection problems.
    const workspaceErrorMessage = String(workspaceConnectionError ?? '').toLowerCase();
    if (workspaceErrorMessage.includes('deadline exceeded') || workspaceErrorMessage.includes('timed out')) {
        return 'Coordinator did not respond. Confirm FileSync is open and both computers are on the same network.';
    }
    if (workspaceErrorMessage.includes('connection refused')) {
        return 'The computer was found, but FileSync is not accepting connections on port 8080.';
    }
    if (workspaceErrorMessage.includes('pairing is closed')) {
        return 'Pairing is closed. Ask the coordinator to click Allow New Devices.';
    }
    if (workspaceErrorMessage.includes('pairing code is invalid') || workspaceErrorMessage.includes('pairing code is incorrect')) {
        return 'Incorrect pairing code. Check the code shown on the coordinator.';
    }
    if (workspaceErrorMessage.includes('too many pairing attempts')) {
        return 'Too many incorrect pairing attempts. Wait five minutes before trying again.';
    }
    if (workspaceErrorMessage.includes('authentication') || workspaceErrorMessage.includes('not registered')) {
        return 'This device is not authenticated. Pair it with the coordinator again.';
    }
    if (workspaceErrorMessage.includes('unavailable')) {
        return 'Coordinator unavailable. Check its address, firewall permission, and network connection.';
    }
    return String(workspaceConnectionError ?? 'Connection failed.');
}

// Rabindra Neupane
// Turns peer file transfer errors into clear messages for the activity log.
function friendlyTransferError(workspaceTransferError: unknown): string {
    // Normalize the transfer error before choosing an explanation.
    const workspaceErrorMessage = String(workspaceTransferError ?? '').toLowerCase();
    if (workspaceErrorMessage.includes('deadline exceeded') || workspaceErrorMessage.includes('timed out')) {
        return 'Destination device did not respond. Confirm FileSync is open and both computers are on the same network.';
    }
    if (workspaceErrorMessage.includes('connection refused')) {
        return 'The destination was found, but FileSync is not accepting connections on port 8080.';
    }
    return String(workspaceTransferError ?? 'Transfer failed.');
}

// Rabindra Neupane
// Updates the connection banner, status dot, and initial tab based on device registration.
function updateConnectionNavigation(workspaceRegistrationStatus: Awaited<ReturnType<typeof GetRegistrationStatus>>) {
    // Find the connection indicator in the navigation.
    const workspaceStatusDot = document.getElementById('connection-tab-status');
    // Find the warning banner shown while disconnected.
    const workspaceConnectionBanner = document.getElementById('connection-banner');
    // Find the banner text that explains the next step.
    const workspaceBannerMessage = document.getElementById('connection-banner-message');
    workspaceStatusDot?.classList.toggle('status-online', workspaceRegistrationStatus.registered);
    workspaceStatusDot?.classList.toggle('status-attention', !workspaceRegistrationStatus.registered);

    // Hide the warning as soon as this device is registered.
    if (workspaceConnectionBanner) workspaceConnectionBanner.hidden = workspaceRegistrationStatus.registered;
    if (workspaceBannerMessage && !workspaceRegistrationStatus.registered) {
        workspaceBannerMessage.textContent = workspaceRegistrationStatus.state === 'revoked'
            ? 'This registration was removed. Pair the device again in Connections.'
            : workspaceRegistrationStatus.state === 'pairing-required'
                ? 'Enter a valid pairing code in Connections before syncing.'
                : 'Finish connection setup before syncing files.';
    }

    if (!registrationTabInitialized) {
        // Switch to the workspace panel that owns the next interaction.
        showDashboardTab(workspaceRegistrationStatus.registered ? 'sync' : 'connections');
        registrationTabInitialized = true;
    }
}

// Rabindra Neupane
// Draws registration details, lockout timers, and retry notices in the Connections tab.
function renderRegistrationStatus(
    workspaceRegistrationContainer: HTMLElement,
    workspaceRegistrationStatus: Awaited<ReturnType<typeof GetRegistrationStatus>>
) {
    // Reflect the current registration state in the Connections tab.
    updateConnectionNavigation(workspaceRegistrationStatus);

    // Track pairing attempts and retry deadlines from the backend response.
    pairingAttemptsRemaining = workspaceRegistrationStatus.pairingAttemptsRemaining ?? 5;
    pairingBlockedUntil = workspaceRegistrationStatus.pairingBlockedUntil
        ? new Date(workspaceRegistrationStatus.pairingBlockedUntil).getTime()
        : 0;
    registrationRetryUntil = !workspaceRegistrationStatus.registered && workspaceRegistrationStatus.retryInSeconds > 0
        ? Date.now() + workspaceRegistrationStatus.retryInSeconds * 1000
        : 0;
    // Keep the remaining lockout visible while pairing is unavailable.
    renderPairingLockout();

    // Map registration states to readable status messages.
    const workspaceStateMessages: Record<string, string> = {
        'not-configured': workspaceRegistrationStatus.coordinator
            ? 'Not started — click Start Coordinator'
            : 'Not connected — choose a coordinator',
        'pairing-required': pairingBlockedUntil > Date.now()
            ? 'Registration temporarily blocked'
            : pairingAttemptsRemaining < 5
                ? `Incorrect pairing code — ${pairingAttemptsRemaining} attempts remaining`
                : 'Pairing required — enter a new code and click Connect',
        'registering': 'Registering with the coordinator',
        'registered': 'Securely connected (mTLS)',
        'reconnecting': workspaceRegistrationStatus.retryInSeconds > 0
            ? `Coordinator unavailable — retrying in ${workspaceRegistrationStatus.retryInSeconds} seconds`
            : 'Coordinator unavailable — retrying',
        'revoked': 'Registration removed — pair this device again',
        'disconnected': 'Disconnected — registration data kept',
        'reconnect-failed': 'Reconnecting failed — coordinator unreachable'
    };
    const selectedRoleValue = document.querySelector<HTMLSelectElement>('#node-role-select')?.value ?? '';
    const workspaceRoleSelected = selectedRoleValue === 'client' || selectedRoleValue === 'coordinator';
    const workspaceDisplayRole = !workspaceRoleSelected && workspaceRegistrationStatus.state === 'not-configured'
        ? 'Not selected'
        : workspaceRegistrationStatus.coordinator
            ? 'Coordinator'
            : 'Client';
    // Choose the display message for the current registration state.
    const workspaceStatusLabel = !workspaceRoleSelected && workspaceRegistrationStatus.state === 'not-configured'
        ? 'Select a role to continue'
        : workspaceStateMessages[workspaceRegistrationStatus.state]
            ?? (workspaceRegistrationStatus.lastError ? friendlyConnectionError(workspaceRegistrationStatus.lastError) : 'Connecting');
    appendDetailRows(workspaceRegistrationContainer, [
        ['Role', workspaceDisplayRole],
        ['Device name', workspaceRegistrationStatus.deviceName || 'Unknown device'],
        ['Coordinator', workspaceRegistrationStatus.coordinator ? workspaceRegistrationStatus.coordinatorAddress || 'This device' : workspaceRegistrationStatus.coordinatorAddress || 'Not selected'],
        ['Status', workspaceStatusLabel],
        ['Device ID', workspaceRegistrationStatus.deviceId || 'Not assigned']
    ]);

    // Find the area for retry hints and diagnostic details.
    const connectionHelpContainer = document.getElementById('connection-help');
    if (connectionHelpContainer) {
        connectionHelpContainer.replaceChildren();
        const showRetryHelp = !workspaceRegistrationStatus.registered
            && workspaceRegistrationStatus.configured
            && workspaceRegistrationStatus.state !== 'not-configured'
            && workspaceRegistrationStatus.state !== 'disconnected'
            && workspaceRegistrationStatus.state !== 'reconnect-failed'
            && Boolean(workspaceRegistrationStatus.lastError);
        if (showRetryHelp) {
            // Create the message that gives the registration retry countdown.
            const workspaceRetryMessage = document.createElement('p');
            workspaceRetryMessage.id = 'registration-retry-message';
            workspaceRetryMessage.textContent = pairingBlockedUntil > Date.now()
                ? 'Registration is paused until the lockout timer reaches zero.'
                : workspaceRegistrationStatus.state === 'pairing-required' || workspaceRegistrationStatus.state === 'revoked'
                    ? 'Automatic registration is paused until a new pairing code is submitted.'
                    : workspaceRegistrationStatus.retryInSeconds > 0
                        ? `Registration will retry automatically in about ${workspaceRegistrationStatus.retryInSeconds} seconds.`
                        : 'Registration will retry automatically.';
            // Put raw registration details in a collapsible section.
            const workspaceTechnicalDetails = document.createElement('details');
            // Give the diagnostics disclosure a readable label.
            const workspaceSummaryLabel = document.createElement('summary');
            workspaceSummaryLabel.textContent = 'Technical details';
            // Preserve line breaks in the raw registration error.
            const workspaceTechnicalError = document.createElement('pre');
            workspaceTechnicalError.textContent = workspaceRegistrationStatus.lastError;
            workspaceTechnicalDetails.append(workspaceSummaryLabel, workspaceTechnicalError);
            // Place the workspace retry message inside the connection help.
            connectionHelpContainer.append(workspaceRetryMessage, workspaceTechnicalDetails);
            renderRetryCountdown();
        }
    }
}

// Check whether this window can call the Go backend.
const hasWailsGo = () => Boolean((window as { go?: unknown }).go);
// Check whether the native event and drag-and-drop hooks are available.
const hasWailsRuntime = () => Boolean((window as { runtime?: unknown }).runtime);

// Rabindra Neupane
// Fetches registration state and registered peers from Go and refreshes the UI.
async function refreshRegistrationStatus() {
    // Show a standalone preview when Wails bindings are unavailable.
    if (!hasWailsGo()) {
        isRegistryReady = false;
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
        const workspaceConnectionBanner = document.getElementById('connection-banner');
        if (workspaceConnectionBanner) workspaceConnectionBanner.hidden = false;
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
        // Recalculate the available transfer actions from the current state.
        updateTransferActions();
        return;
    }
    if (registrationRefreshRunning) return;
    registrationRefreshRunning = true;
    // Find where to display the latest registration result.
    const registrationStatusLabel = document.getElementById('registration-status');
    try {
        // Read the device role, identity, and registration from Go.
        const workspaceRegistrationStatus = await GetRegistrationStatus();
        localNodeDeviceID = workspaceRegistrationStatus.deviceId;
        localNodeDisplayName = workspaceRegistrationStatus.deviceName;
        localNodeNetworkAddress = workspaceRegistrationStatus.localAddress;
        isLocalCoordinator = workspaceRegistrationStatus.coordinator;
        isRegistryReady = workspaceRegistrationStatus.registered;
        latestRegistrationState = workspaceRegistrationStatus.state || 'not-configured';
        latestCoordinatorAddress = workspaceRegistrationStatus.coordinatorAddress || '';
        workspaceLatestDiscoverable = (workspaceRegistrationStatus as { discoverable?: boolean }).discoverable ?? true;

        // Log registration only when its meaningful state changes, not on every five-second refresh.
        const registrationStateKey = [
            workspaceRegistrationStatus.coordinator ? 'coordinator' : 'client',
            workspaceRegistrationStatus.configured ? 'configured' : 'not-configured',
            workspaceRegistrationStatus.registered ? 'registered' : 'not-registered',
            workspaceRegistrationStatus.state || '',
        ].join(':');
        if (registrationStateKey !== lastRegistrationState) {
            lastRegistrationState = registrationStateKey;
            // Convert the registration role flag into a visible label.
            const workspaceRoleName = workspaceRegistrationStatus.coordinator ? 'Coordinator' : 'Client';
            if (workspaceRegistrationStatus.registered) {
                appendSystemLog('info', `${workspaceRoleName} registration is active and authenticated`);
            } else if (workspaceRegistrationStatus.configured) {
                appendSystemLog('warn', `${workspaceRoleName} registration is configured but not connected`);
            } else {
                appendSystemLog('info', `${workspaceRoleName} role selected; registration is not configured`);
            }
        }

        // Find where the local device name is shown in the sidebar.
        const sidebarDeviceName = document.getElementById('sidebar-device-name');
        // Find where the device's LAN address is shown in the sidebar.
        const sidebarDeviceAddress = document.getElementById('sidebar-device-address');
        // Find the sidebar badge that displays the current role.
        const sidebarRoleBadge = document.getElementById('sidebar-role');
        // Find the navigation indicator to update connection styling.
        const workspaceConnectionDot = document.getElementById('connection-tab-status');
        if (sidebarDeviceName) sidebarDeviceName.textContent = workspaceRegistrationStatus.deviceName || 'This device';
        if (sidebarDeviceAddress) sidebarDeviceAddress.textContent = workspaceRegistrationStatus.localAddress || 'Address unavailable';
        if (sidebarRoleBadge) sidebarRoleBadge.textContent = workspaceRegistrationStatus.coordinator ? 'Coordinator' : 'Client';
        if (workspaceConnectionDot) {
            // Reflect the status online state in the control’s styling.
            workspaceConnectionDot.classList.toggle('status-online', workspaceRegistrationStatus.registered);
            workspaceConnectionDot.classList.toggle('status-attention', !workspaceRegistrationStatus.registered && workspaceRegistrationStatus.configured);
        }

        const nodeRoleSelectElement = document.querySelector<HTMLSelectElement>('#node-role-select');
        // Find the address field used for the client role.
        const coordinatorAddressInput = document.querySelector<HTMLInputElement>('#coordinator-address');
        if (!registrationSettingsLoaded && !registrationSettingsEdited && nodeRoleSelectElement && coordinatorAddressInput) {
            const hasOrRole = workspaceRegistrationStatus.coordinator
                || workspaceRegistrationStatus.configured
                || workspaceRegistrationStatus.registered
                || (workspaceRegistrationStatus.state && workspaceRegistrationStatus.state !== 'not-configured');
            nodeRoleSelectElement.value = hasOrRole
                ? (workspaceRegistrationStatus.coordinator ? 'coordinator' : 'client')
                : '';
            coordinatorAddressInput.value = '';
            // Update whether the coordinator address input can accept input.
            coordinatorAddressInput.disabled = workspaceRegistrationStatus.coordinator;
        }
        // Keep the pending role visible while the user edits connection settings.
        const selectedRoleValue = nodeRoleSelectElement?.value || '';
        const displayedCoordinatorMode = registrationSettingsEdited
            ? (selectedRoleValue === 'coordinator')
            : (selectedRoleValue === 'coordinator' || workspaceRegistrationStatus.coordinator);
        // Show the pairing actions available to the current device role.
        updatePairingControls(displayedCoordinatorMode);
        registrationSettingsLoaded = true;
        if (registrationStatusLabel) {
            // Render the registration status using the current state.
            renderRegistrationStatus(registrationStatusLabel, workspaceRegistrationStatus);
            showPendingRole(displayedCoordinatorMode);
        }
        if ((!workspaceRegistrationStatus.configured || !workspaceRegistrationStatus.registered) && !showsDiscoveryResults) renderRegisteredDevices([]);
        if (workspaceRegistrationStatus.configured && workspaceRegistrationStatus.registered && !showsDiscoveryResults) {
            // Load the peers registered with the coordinator.
            const workspaceRegisteredDevices = await GetRegisteredDevices();
            if (!showsDiscoveryResults) renderRegisteredDevices(workspaceRegisteredDevices);
        }
        if (workspaceRegistrationStatus.registered && !workspaceRegistrationStatus.coordinator) {
            // Find the entry field so the used pairing code can be cleared.
            const pairingCodeField = document.querySelector<HTMLInputElement>('#pairing-code');
            if (pairingCodeField) pairingCodeField.value = '';
        }
        if (workspaceRegistrationStatus.coordinator) await refreshPairingStatus();
    } catch (workspaceRegistrationError) {
        isRegistryReady = false;
        // Convert the registration failure to a message a user can act on.
        const registrationErrorMessage = friendlyConnectionError(workspaceRegistrationError);
        // Build a stable error key to recognize repeated failures.
        const registrationErrorKey = `error:${registrationErrorMessage}`;
        if (registrationErrorKey !== lastRegistrationState) {
            lastRegistrationState = registrationErrorKey;
            appendSystemLog('error', `Registration: ${registrationErrorMessage}`);
        }
        if (registrationStatusLabel) registrationStatusLabel.textContent = registrationErrorMessage;
        showConnectionHelp(workspaceRegistrationError);
        if (!showsDiscoveryResults) {
            selectedDeviceAddress = null;
            // Find the registered peer list to update after the failure.
            const workspaceDevicesContainer = document.getElementById('connected-devices');
            if (workspaceDevicesContainer) {
                workspaceDevicesContainer.textContent = matchesStartupFailure(workspaceRegistrationError)
                    ? 'Registered devices are unavailable because local registration failed to start.'
                    : 'Coordinator unavailable. Registration will retry automatically.';
                observeDeviceList();
            }
        }
        // Recalculate the available transfer actions from the current state.
        updateTransferActions();
    } finally {
        registrationRefreshRunning = false;
        updateTransferActions();
    }
}

// Role selector dropdown in Connections.
const nodeRoleSelect = document.querySelector<HTMLSelectElement>('#node-role-select');
const isCoordinatorRole = () => nodeRoleSelect?.value === 'coordinator';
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
    const workspaceLockoutBanner = document.getElementById('pairing-lockout');
    // Apply client lockout rules only while the Client role is selected.
    const workspaceClientSelected = !isCoordinatorRole();
    // Compute the lockout from its deadline so ticks cannot drift.
    const workspaceRemainingSeconds = Math.max(0, Math.ceil((pairingBlockedUntil - Date.now()) / 1000));
    // Keep pairing disabled while a client lockout is still active.
    const workspacePairingBlocked = workspaceClientSelected && workspaceRemainingSeconds > 0;
    if (!workspaceLockoutBanner) return;

    if (pairingCodeInput) pairingCodeInput.disabled = workspacePairingBlocked;
    if (saveCoordinatorButton) saveCoordinatorButton.disabled = workspacePairingBlocked;
    // Update the visibility of the workspace lockout banner for the current view.
    workspaceLockoutBanner.hidden = !workspacePairingBlocked;

    if (workspacePairingBlocked) {
        // Convert the lockout deadline to whole minutes.
        const workspaceRemainingMinutes = Math.floor(workspaceRemainingSeconds / 60);
        // Pad the remaining seconds for a stable countdown label.
        const workspaceFormattedSeconds = String(workspaceRemainingSeconds % 60).padStart(2, '0');
        workspaceLockoutBanner.replaceChildren();
        // Create the heading that explains the temporary pairing lock.
        const workspaceLockoutHeading = document.createElement('strong');
        workspaceLockoutHeading.textContent = 'Too many incorrect pairing attempts.';
        // Create the live countdown text beside the heading.
        const workspaceCountdownSpan = document.createElement('span');
        workspaceCountdownSpan.textContent = ` Try again in ${workspaceRemainingMinutes}:${workspaceFormattedSeconds}`;
        workspaceLockoutBanner.append(workspaceLockoutHeading, workspaceCountdownSpan);
        return;
    }

    if (pairingBlockedUntil > 0 && workspaceRemainingSeconds === 0) pairingBlockedUntil = 0;
    // Replace the previous workspace lockout banner contents as a single update.
    workspaceLockoutBanner.replaceChildren();
}

// Rabindra Neupane
// Updates the automatic registration retry countdown once per second.
function renderRetryCountdown() {
    // Find the retry message to update on each timer tick.
    const retryMessageElement = document.getElementById('registration-retry-message');
    // Keep the retry timer quiet while the pairing lockout is active.
    if (!retryMessageElement || pairingBlockedUntil > Date.now() || registrationRetryUntil <= 0) return;
    // Calculate the time remaining without letting it fall below zero.
    const workspaceRemainingSeconds = Math.max(0, Math.ceil((registrationRetryUntil - Date.now()) / 1000));
    retryMessageElement.textContent = workspaceRemainingSeconds > 0
        ? `Registration will retry automatically in ${workspaceRemainingSeconds} ${workspaceRemainingSeconds === 1 ? 'second' : 'seconds'}.`
        : 'Registration retrying now...';
}

// Rabindra Neupane
// Shows raw connection error details inside a collapsible panel.
function showConnectionHelp(workspaceConnectionError: unknown) {
    // Find where connection errors can display technical details.
    const connectionHelpContainer = document.getElementById('connection-help');
    if (!connectionHelpContainer) return;
    connectionHelpContainer.replaceChildren();
    // Create an expandable section for the full error.
    const workspaceTechnicalDetails = document.createElement('details');
    // Create the label that opens the technical details.
    const workspaceSummaryLabel = document.createElement('summary');
    workspaceSummaryLabel.textContent = 'Technical details';
    // Preserve formatting in the backend error text.
    const workspaceTechnicalError = document.createElement('pre');
    workspaceTechnicalError.textContent = String(workspaceConnectionError ?? 'No additional details.');
    workspaceTechnicalDetails.append(workspaceSummaryLabel, workspaceTechnicalError);
    // Place the workspace technical details inside the connection help.
    connectionHelpContainer.append(workspaceTechnicalDetails);
}

// Rabindra Neupane
// Previews the selected device role in the status card before changes are saved.
function showPendingRole(workspaceIsCoordinator: boolean) {
    const selectedRoleValue = nodeRoleSelect?.value ?? '';
    const registrationStatusContainer = document.getElementById('registration-status');
    if (!selectedRoleValue && !isLocalCoordinator && !isRegistryReady) {
        if (registrationStatusContainer) {
            appendDetailRows(registrationStatusContainer, [
                ['Role', 'Not selected'],
                ['Device name', localNodeDisplayName || 'Unknown device'],
                ['Coordinator', 'Not selected'],
                ['Status', 'Select a role to continue'],
                ['Device ID', localNodeDeviceID || 'Not assigned']
            ]);
        }
        return;
    }
    // Keep the saved settings when the form has no edits.
    if (!registrationSettingsEdited) return;
    if (!registrationStatusContainer) return;

    // Convert the selected role to its readable name.
    const workspaceSelectedRole = workspaceIsCoordinator ? 'Coordinator' : 'Client';
    // Explain what still needs to happen for the selected role.
    const workspacePendingStatus = workspaceIsCoordinator
        ? 'Not started — click Start Coordinator'
        : 'Not connected — enter the pairing code and click Connect';
    appendDetailRows(registrationStatusContainer, [
        ['Role', workspaceSelectedRole],
        ['Device name', localNodeDisplayName || 'Unknown device'],
        ['Coordinator', workspaceIsCoordinator ? (localNodeNetworkAddress || 'Not started') : (coordinatorAddressInput?.value.trim() || 'Not selected')],
        ['Status', workspacePendingStatus],
        ['Device ID', localNodeDeviceID || 'Not assigned']
    ]);
}

// Rabindra Neupane
// Toggles client vs coordinator controls whenever the user switches node role.
function updatePairingControls(workspaceIsCoordinator: boolean) {
    // Find the controls for connecting to another coordinator.
    const workspaceSelectedRole = nodeRoleSelect?.value ?? '';
    const workspaceRoleChosen = workspaceSelectedRole === 'client' || workspaceSelectedRole === 'coordinator';
    const workspaceClientControls = document.getElementById('client-connection-controls');
    // Resolve the client pairing fields before updating its view.
    const clientPairingFields = document.getElementById('client-pairing-fields');
    const toggleManualButton = document.getElementById('toggle-manual-coordinator-button');
    const returnFindButton = document.getElementById('change-coordinator-button');
    // Resolve the client connected panel before updating its view.
    const clientConnectedPanel = document.getElementById('client-connected-panel');
    const clientConnectedTitle = document.getElementById('client-connected-title');
    const clientConnectedSubtitle = document.getElementById('client-connected-subtitle');
    // Resolve the client connected details before updating its view.
    const clientConnectedDetails = document.getElementById('client-connected-details');
    const workspaceDisconnectButton = document.querySelector<HTMLButtonElement>('#disconnect-coordinator-button');
    const workspaceReconnectButton = document.querySelector<HTMLButtonElement>('#reconnect-coordinator-button');
    // Resolve the coordinator start card before updating its view.
    const coordinatorStartCard = document.getElementById('coordinator-start-card');
    // Find the controls for pairing clients with this coordinator.
    const workspaceCoordinatorControls = document.getElementById('coordinator-pairing-controls');
    // Show pairing controls only when the coordinator role is already running.
    const workspaceCoordinatorStarted = workspaceRoleChosen && workspaceIsCoordinator && isLocalCoordinator && !registrationSettingsEdited;
    const clientSavedIdentity = Boolean(localNodeDeviceID) && Boolean(latestCoordinatorAddress);
    const clientConnectedView = workspaceRoleChosen && !workspaceIsCoordinator && !registrationSettingsEdited && (
        latestRegistrationState === 'registered'
        || latestRegistrationState === 'disconnected'
        || (clientSavedIdentity && (
            latestRegistrationState === 'registering'
            || latestRegistrationState === 'reconnecting'
            || latestRegistrationState === 'reconnect-failed'
        ))
    );
    const showPairingFields = workspaceRoleChosen && !workspaceIsCoordinator && !clientConnectedView && (
        clientFieldsOpen
        || Boolean(coordinatorAddressInput?.value.trim())
        || ['pairing-required', 'registering', 'reconnecting'].includes(latestRegistrationState)
    );

    // Resolve the workspace setup column before updating its view.
    const workspaceSetupColumn = document.querySelector<HTMLElement>('.setup-column');
    const workspaceConnectionSummary = document.querySelector<HTMLElement>('.connection-summary');
    const registeredDevicesSection = document.querySelector<HTMLElement>('.registered-devices-section');
    if (workspaceSetupColumn) workspaceSetupColumn.hidden = !workspaceRoleChosen;
    if (workspaceConnectionSummary) workspaceConnectionSummary.hidden = !workspaceRoleChosen;
    if (registeredDevicesSection) registeredDevicesSection.hidden = !workspaceRoleChosen;
    if (workspaceClientControls) workspaceClientControls.hidden = !workspaceRoleChosen || workspaceIsCoordinator || clientConnectedView;
    // Resolve the find coordinator button before updating its view.
    const findCoordinatorButton = document.getElementById('find-coordinator-button');
    const coordinatorSearchResults = document.getElementById('coordinator-search-results');
    if (findCoordinatorButton) findCoordinatorButton.hidden = showPairingFields;
    if (coordinatorSearchResults) coordinatorSearchResults.hidden = showPairingFields;
    if (clientPairingFields) clientPairingFields.hidden = !showPairingFields;
    if (toggleManualButton) toggleManualButton.hidden = showPairingFields;
    if (returnFindButton) returnFindButton.hidden = !showPairingFields;
    if (clientConnectedPanel) clientConnectedPanel.hidden = !clientConnectedView;
    if (coordinatorStartCard) coordinatorStartCard.hidden = !workspaceRoleChosen || !workspaceIsCoordinator || workspaceCoordinatorStarted;
    if (workspaceCoordinatorControls) workspaceCoordinatorControls.hidden = !workspaceCoordinatorStarted;
    // Resolve the start address preview before updating its view.
    const startAddrPreview = document.getElementById('coordinator-address-preview');
    if (startAddrPreview) startAddrPreview.textContent = localNodeNetworkAddress || 'Detecting...';
    const customNameInput = document.querySelector<HTMLInputElement>('#coordinator-custom-name');
    if (customNameInput && document.activeElement !== customNameInput && !customNameInput.dataset.userEdited) {
        customNameInput.value = localNodeDisplayName || '';
    }
    // Resolve the workspace start discoverable before updating its view.
    const workspaceStartDiscoverable = document.querySelector<HTMLInputElement>('#coordinator-discoverable');
    if (workspaceStartDiscoverable && !workspaceStartDiscoverable.dataset.userEdited) workspaceStartDiscoverable.checked = workspaceLatestDiscoverable;
    const clientLockedCoordinator = !isLocalCoordinator && (isRegistryReady || latestRegistrationState === 'registered');
    const coordinatorLockedSession = isLocalCoordinator;
    const workspaceRoleLocked = clientLockedCoordinator || coordinatorLockedSession;
    if (nodeRoleSelect) {
        nodeRoleSelect.value = workspaceRoleChosen ? (workspaceIsCoordinator ? 'coordinator' : 'client') : '';
        // Update whether the node role select can accept input.
        nodeRoleSelect.disabled = workspaceRoleLocked;
        const workspaceCoordOpt = nodeRoleSelect.querySelector<HTMLOptionElement>('option[value="coordinator"]');
        if (workspaceCoordOpt) workspaceCoordOpt.disabled = clientLockedCoordinator;
        nodeRoleSelect.title = clientLockedCoordinator
            ? 'Disconnect or Forget your current coordinator before switching to Coordinator mode.'
            : coordinatorLockedSession
                ? 'End Coordinator Session before switching roles.'
                : '';
    }
    // Resolve the workspace role hint before updating its view.
    const workspaceRoleHint = document.getElementById('node-role-hint');
    if (workspaceRoleHint) {
        workspaceRoleHint.textContent = !workspaceRoleChosen
            ? 'Choose Client to pair with a coordinator, or Coordinator to host a sync group.'
            : clientLockedCoordinator
                ? 'Disconnect or Forget your current coordinator before switching to Coordinator.'
                : coordinatorLockedSession
                    ? 'End Coordinator Session before switching to Client or changing role.'
                    : workspaceIsCoordinator
                        ? 'Manages device registry, pairing window, and chunk inventory.'
                        : 'Pairs with a coordinator using mutual TLS certificates.';
    }
    // Resolve the node role selector bar before updating its view.
    const nodeRoleSelectorBar = document.getElementById('role-selector-bar');
    if (nodeRoleSelectorBar) {
        nodeRoleSelectorBar.classList.toggle('is-coordinator', workspaceRoleChosen && workspaceIsCoordinator);
        // Reflect the is client state in the control’s styling.
        nodeRoleSelectorBar.classList.toggle('is-client', workspaceRoleChosen && !workspaceIsCoordinator);
        nodeRoleSelectorBar.classList.toggle('is-locked', workspaceRoleLocked);
    }
    const workspaceRoleBadge = document.getElementById('node-role-badge');
    if (workspaceRoleBadge) {
        // Reflect the is coordinator state in the control’s styling.
        workspaceRoleBadge.classList.toggle('is-coordinator', workspaceRoleChosen && workspaceIsCoordinator);
        workspaceRoleBadge.classList.toggle('is-client', workspaceRoleChosen && !workspaceIsCoordinator);
        workspaceRoleBadge.textContent = !workspaceRoleChosen
            ? 'Select a role'
            : clientLockedCoordinator
                ? 'Client · Locked'
                : coordinatorLockedSession
                    ? 'Coordinator · Locked'
                    : workspaceIsCoordinator
                        ? 'Coordinator'
                        : 'Client';
    }
    if (coordinatorAddressInput) coordinatorAddressInput.disabled = workspaceIsCoordinator;

    if (clientConnectedView) {
        const workspaceIsDisconnected = latestRegistrationState === 'disconnected';
        const isReconnectFailed = latestRegistrationState === 'reconnect-failed';
        const workspaceIsReconnecting = latestRegistrationState === 'registering' || latestRegistrationState === 'reconnecting';
        if (clientConnectedTitle) {
            // Display the new client connected title text without interpreting it as markup.
            clientConnectedTitle.textContent = workspaceIsDisconnected
                ? 'Disconnected from coordinator'
                : isReconnectFailed
                    ? 'Reconnecting failed'
                    : workspaceIsReconnecting
                        ? 'Reconnecting to coordinator...'
                        : 'Connected to coordinator';
        }
        if (clientConnectedSubtitle) {
            // Display the new client connected subtitle text without interpreting it as markup.
            clientConnectedSubtitle.textContent = workspaceIsDisconnected
                ? 'Connection is paused. Saved registration data is intact so you can reconnect anytime.'
                : isReconnectFailed
                    ? 'Could not reach the coordinator after 3 attempts. Click Reconnect to try again.'
                    : workspaceIsReconnecting
                        ? 'Connecting with your saved mTLS registration...'
                        : 'This device is paired with mTLS and ready to sync.';
        }
        if (clientConnectedDetails) {
            appendDetailRows(clientConnectedDetails, [
                ['Coordinator', latestCoordinatorAddress || 'Unknown'],
                ['Device ID', localNodeDeviceID || 'Assigned'],
                ['Status', workspaceIsDisconnected ? 'Disconnected (saved)' : isReconnectFailed ? 'Reconnecting failed' : workspaceIsReconnecting ? 'Reconnecting...' : 'Connected (mTLS)'],
            ]);
        }
        if (workspaceDisconnectButton) {
            // Update the visibility of the workspace disconnect button for the current view.
            workspaceDisconnectButton.hidden = workspaceIsDisconnected || isReconnectFailed;
            workspaceDisconnectButton.disabled = workspaceIsReconnecting;
        }
        if (workspaceReconnectButton) {
            // Update the visibility of the workspace reconnect button for the current view.
            workspaceReconnectButton.hidden = !(workspaceIsDisconnected || isReconnectFailed);
            workspaceReconnectButton.disabled = workspaceIsReconnecting;
        }
    }

    if (saveCoordinatorButton) {
        // Display the new save coordinator button text without interpreting it as markup.
        saveCoordinatorButton.textContent = workspaceIsCoordinator ? 'Start Coordinator' : 'Connect';
        saveCoordinatorButton.hidden = workspaceIsCoordinator ? (!workspaceRoleChosen || workspaceCoordinatorStarted) : (!workspaceRoleChosen || !showPairingFields || clientConnectedView);
        if (workspaceIsCoordinator && coordinatorStartCard && saveCoordinatorButton.parentElement !== coordinatorStartCard) {
            // Place the save coordinator button inside the coordinator start card.
            coordinatorStartCard.append(saveCoordinatorButton);
        } else if (!workspaceIsCoordinator) {
            const workspacePairingActions = document.querySelector('.client-pairing-actions');
            if (workspacePairingActions && saveCoordinatorButton.parentElement !== workspacePairingActions) {
                // Place the save coordinator button inside the workspace pairing actions.
                workspacePairingActions.prepend(saveCoordinatorButton);
            }
        }
    }
    showPendingRole(workspaceIsCoordinator);
}

// Rabindra Neupane
// Updates the coordinator pairing window countdown every second.
function renderPairingCountdown() {
    // Find the spot used to show the current pairing code.
    const pairingCodeDisplay = document.getElementById('pairing-code-display');
    // Find the label that displays when the code expires.
    const workspacePairingCountdown = document.getElementById('pairing-countdown');
    const stopPairingButton = document.querySelector<HTMLButtonElement>('#stop-pairing-button');
    if (!pairingCodeDisplay || !workspacePairingCountdown || !activePairingCode || pairingExpiresAt <= 0) {
        if (stopPairingButton) {
            // Apply the is hidden slot style for this state.
            stopPairingButton.classList.add('is-hidden-slot');
            stopPairingButton.disabled = true;
        }
        return;
    }

    // Calculate the remaining pairing time from the actual deadline.
    const workspaceRemainingSeconds = Math.max(0, Math.ceil((pairingExpiresAt - Date.now()) / 1000));
    // Clear expired codes so they cannot be copied from the card.
    if (workspaceRemainingSeconds === 0) {
        pairingCodeDisplay.textContent = 'Pairing closed';
        workspacePairingCountdown.textContent = 'Code expired. Create another code when the client is ready.';
        activePairingCode = '';
        pairingExpiresAt = 0;
        if (stopPairingButton) {
            stopPairingButton.classList.add('is-hidden-slot');
            // Update whether the stop pairing button can accept input.
            stopPairingButton.disabled = true;
        }
        return;
    }
    if (stopPairingButton) {
        // Clear the is hidden slot style when the state ends.
        stopPairingButton.classList.remove('is-hidden-slot');
        stopPairingButton.disabled = false;
    }
    // Break the remaining pairing time into full minutes.
    const workspaceRemainingMinutes = Math.floor(workspaceRemainingSeconds / 60);
    // Pad seconds so the pairing countdown stays easy to scan.
    const workspaceFormattedSeconds = String(workspaceRemainingSeconds % 60).padStart(2, '0');
    pairingCodeDisplay.textContent = activePairingCode.replace(/(\d{3})(\d{3})/, '$1 $2');
    workspacePairingCountdown.textContent = `${workspaceRemainingMinutes}:${workspaceFormattedSeconds} remaining`;
}

// Rabindra Neupane
// Reads the active coordinator pairing code and expiration time from Go.
async function refreshPairingStatus() {
    // Find where to display the current coordinator pairing state.
    const pairingCodeDisplay = document.getElementById('pairing-code-display');
    // Find the timer text that accompanies the pairing code.
    const workspacePairingCountdown = document.getElementById('pairing-countdown');
    if (!pairingCodeDisplay || !workspacePairingCountdown) return;
    const stopPairingButton = document.querySelector<HTMLButtonElement>('#stop-pairing-button');
    // Report failure through this view’s status text.
    try {
        // Ask the coordinator service whether its pairing window is open.
        const workspacePairingStatus = await GetCoordinatorPairingStatus();
        if (!workspacePairingStatus.active) {
            activePairingCode = '';
            pairingExpiresAt = 0;
            // Display the new pairing code display text without interpreting it as markup.
            pairingCodeDisplay.textContent = 'Pairing closed';
            workspacePairingCountdown.textContent = 'Create a code when the client is ready.';
            if (stopPairingButton) {
                // Apply the is hidden slot style for this state.
                stopPairingButton.classList.add('is-hidden-slot');
                stopPairingButton.disabled = true;
            }
            return;
        }
        activePairingCode = workspacePairingStatus.code ?? '';
        pairingExpiresAt = workspacePairingStatus.expiresAt ? new Date(workspacePairingStatus.expiresAt).getTime() : 0;
        // Display how much time remains on the active pairing code.
        renderPairingCountdown();
    } catch (pairingStatusError) {
        if (stopPairingButton) {
            // Apply the is hidden slot style for this state.
            stopPairingButton.classList.add('is-hidden-slot');
            stopPairingButton.disabled = true;
        }
        pairingCodeDisplay.textContent = 'Pairing unavailable';
        // Display the new workspace pairing countdown text without interpreting it as markup.
        workspacePairingCountdown.textContent = friendlyConnectionError(pairingStatusError);
    }
}

// Stops coordinator-only services as soon as the user intentionally selects Client.
async function switchClientRole() {
    // Keep the role controls stable while the backend saves the new client state.
    if (saveCoordinatorButton) saveCoordinatorButton.disabled = true;
    try {
        // Switch to Client mode while preserving any saved client pairing credentials.
        await SwitchToClientMode();
        registrationSettingsEdited = false;
        showsDiscoveryResults = false;
        if (pairingCodeInput) pairingCodeInput.value = '';
        // Reload Local Node and role details from the backend's confirmed state.
        await refreshRegistrationStatus();
    } catch (roleChangeError) {
        if (nodeRoleSelect) nodeRoleSelect.value = 'coordinator';
        // Show the pairing actions available to the current device role.
        updatePairingControls(true);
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
    const workspaceSelectedText = nodeRoleSelect.value;
    if (isLocalCoordinator && workspaceSelectedText !== 'coordinator') {
        nodeRoleSelect.value = 'coordinator';
        return;
    }
    if (!workspaceSelectedText) {
        registrationSettingsEdited = false;
        updatePairingControls(false);
        // Reload status from the backend so the view reflects the current connection.
        void refreshRegistrationStatus();
        return;
    }
    const workspaceWantsCoordinator = workspaceSelectedText === 'coordinator';
    if (workspaceWantsCoordinator && !isLocalCoordinator && (isRegistryReady || latestRegistrationState === 'registered')) {
        nodeRoleSelect.value = 'client';
        return;
    }
    registrationSettingsEdited = true;
    if (!workspaceWantsCoordinator && coordinatorAddressInput) coordinatorAddressInput.value = '';
    // Show the pairing actions available to the current device role.
    updatePairingControls(workspaceWantsCoordinator);
    if (!workspaceWantsCoordinator) void switchClientRole();
});
coordinatorAddressInput?.addEventListener('input', () => {
    registrationSettingsEdited = true;
    showPendingRole(false);
});
// Handle input events from the pairing code input.
pairingCodeInput?.addEventListener('input', () => {
    pairingCodeInput.value = pairingCodeInput.value.replace(/\D/g, '').slice(0, 6);
    registrationSettingsEdited = true;
});
// Handle keydown events from the pairing code input.
pairingCodeInput?.addEventListener('keydown', currentBrowserEvent => {
    if (currentBrowserEvent.key === 'Enter' && saveCoordinatorButton && !saveCoordinatorButton.disabled && !saveCoordinatorButton.hidden) {
        currentBrowserEvent.preventDefault();
        saveCoordinatorButton.click();
    }
});
document.getElementById('toggle-manual-coordinator-button')?.addEventListener('click', () => {
    showsDiscoveryResults = false;
    coordinatorSearchRunning = false;
    // Resolve the coordinator search results before updating its view.
    const coordinatorSearchResultsElement = document.getElementById('coordinator-search-results');
    if (coordinatorSearchResultsElement) coordinatorSearchResultsElement.replaceChildren();
    const workspaceFindBtn = document.querySelector<HTMLButtonElement>('#find-coordinator-button');
    if (workspaceFindBtn) workspaceFindBtn.disabled = false;
    clientFieldsOpen = true;
    // Show the pairing actions available to the current device role.
    updatePairingControls(false);
    coordinatorAddressInput?.focus();
});
document.getElementById('change-coordinator-button')?.addEventListener('click', () => {
    clientFieldsOpen = false;
    if (coordinatorAddressInput) coordinatorAddressInput.value = '';
    if (pairingCodeInput) pairingCodeInput.value = '';
    registrationSettingsEdited = false;
    updatePairingControls(false);
});
document.getElementById('disconnect-coordinator-button')?.addEventListener('click', async () => {
    // Resolve the button before updating its view.
    const querySelectorBtn = document.querySelector<HTMLButtonElement>('#disconnect-coordinator-button');
    if (querySelectorBtn) querySelectorBtn.disabled = true;
    try {
        await DisconnectFromCoordinator();
        registrationSettingsEdited = false;
        // Reload status from the backend so the view reflects the current connection.
        await refreshRegistrationStatus();
    } catch (workspaceDisconnectError) {
        showConnectionHelp(workspaceDisconnectError);
    } finally {
        if (querySelectorBtn) querySelectorBtn.disabled = latestRegistrationState === 'registering' || latestRegistrationState === 'reconnecting';
    }
});
document.getElementById('reconnect-coordinator-button')?.addEventListener('click', async () => {
    // Resolve the button before updating its view.
    const querySelectorBtn = document.querySelector<HTMLButtonElement>('#reconnect-coordinator-button');
    if (querySelectorBtn) querySelectorBtn.disabled = true;
    try {
        await ReconnectToCoordinator();
        registrationSettingsEdited = false;
        // Reload status from the backend so the view reflects the current connection.
        await refreshRegistrationStatus();
    } catch (workspaceReconnectError) {
        showConnectionHelp(workspaceReconnectError);
    } finally {
        if (querySelectorBtn) querySelectorBtn.disabled = false;
    }
});
document.getElementById('connected-change-coordinator-button')?.addEventListener('click', async () => {
    const workspaceConfirmedValue = await showConfirmDialog({
        title: 'Switch Coordinator?',
        // Keep the user-visible message with its corresponding state.
        message: 'Clear your current coordinator pairing so you can choose a new one?',
        confirmLabel: 'Switch',
        variant: 'danger',
    });
    // Treat cancellation as a no-op for this action.
    if (!workspaceConfirmedValue) return;
    const querySelectorBtn = document.querySelector<HTMLButtonElement>('#connected-change-coordinator-button');
    if (querySelectorBtn) querySelectorBtn.disabled = true;
    try {
        await ForgetCoordinatorRegistration();
        clientFieldsOpen = false;
        registrationSettingsEdited = false;
        if (coordinatorAddressInput) coordinatorAddressInput.value = '';
        if (pairingCodeInput) pairingCodeInput.value = '';
        // Reload status from the backend so the view reflects the current connection.
        await refreshRegistrationStatus();
    } catch (workspaceChangeError) {
        showConnectionHelp(workspaceChangeError);
    } finally {
        if (querySelectorBtn) querySelectorBtn.disabled = latestRegistrationState === 'registering' || latestRegistrationState === 'reconnecting';
    }
});
document.getElementById('forget-registration-button')?.addEventListener('click', async () => {
    const workspaceConfirmedValue = await showConfirmDialog({
        title: 'Forget Registration Data?',
        // Keep the user-visible message with its corresponding state.
        message: 'Delete saved coordinator registration and certificates? You will need a new pairing code to reconnect.',
        confirmLabel: 'Forget',
        variant: 'danger',
    });
    // Treat cancellation as a no-op for this action.
    if (!workspaceConfirmedValue) return;
    const querySelectorBtn = document.querySelector<HTMLButtonElement>('#forget-registration-button');
    if (querySelectorBtn) querySelectorBtn.disabled = true;
    try {
        await ForgetCoordinatorRegistration();
        clientFieldsOpen = false;
        registrationSettingsEdited = false;
        if (coordinatorAddressInput) coordinatorAddressInput.value = '';
        if (pairingCodeInput) pairingCodeInput.value = '';
        // Reload status from the backend so the view reflects the current connection.
        await refreshRegistrationStatus();
    } catch (workspaceForgetError) {
        showConnectionHelp(workspaceForgetError);
    } finally {
        if (querySelectorBtn) querySelectorBtn.disabled = latestRegistrationState === 'registering' || latestRegistrationState === 'reconnecting';
    }
});
document.getElementById('stop-pairing-button')?.addEventListener('click', async () => {
    // Resolve the workspace stop button before updating its view.
    const workspaceStopBtn = document.querySelector<HTMLButtonElement>('#stop-pairing-button');
    if (workspaceStopBtn) workspaceStopBtn.disabled = true;
    try {
        await StopCoordinatorPairing();
        await refreshPairingStatus();
    } catch (workspaceStopError) {
        showConnectionHelp(workspaceStopError);
    } finally {
        if (workspaceStopBtn) workspaceStopBtn.disabled = false;
    }
});
document.getElementById('stop-coordinator-button')?.addEventListener('click', async () => {
    const workspaceConfirmedValue = await showConfirmDialog({
        title: 'End Coordinator Session?',
        // Keep the user-visible message with its corresponding state.
        message: 'Connected clients will go offline until you start the coordinator again.',
        confirmLabel: 'End Session',
        variant: 'danger',
    });
    // Treat cancellation as a no-op for this action.
    if (!workspaceConfirmedValue) return;
    const stopCoordBtn = document.querySelector<HTMLButtonElement>('#stop-coordinator-button');
    if (stopCoordBtn) stopCoordBtn.disabled = true;
    try {
        await StopCoordinatorRegistry();
        registrationSettingsEdited = false;
        if (nodeRoleSelect) nodeRoleSelect.value = 'coordinator';
        // Reload status from the backend so the view reflects the current connection.
        await refreshRegistrationStatus();
    } catch (workspaceStopError) {
        showConnectionHelp(workspaceStopError);
    } finally {
        if (stopCoordBtn) stopCoordBtn.disabled = false;
    }
});
document.getElementById('copy-coordinator-address-button')?.addEventListener('click', async currentBrowserEvent => {
    const currentActionButton = currentBrowserEvent.currentTarget as HTMLButtonElement | null;
    if (!localNodeNetworkAddress || !navigator.clipboard) return;
    try {
        await navigator.clipboard.writeText(localNodeNetworkAddress);
        if (currentActionButton) {
            const textContentOrig = currentActionButton.textContent;
            // Display the new action button text without interpreting it as markup.
            currentActionButton.textContent = 'Copied!';
            window.setTimeout(() => { currentActionButton.textContent = textContentOrig; }, 1400);
        }
    } catch {
        // Ignore clipboard errors when unavailable.
    }
});
document.getElementById('coordinator-custom-name')?.addEventListener('input', caughtOperationError => {
    (caughtOperationError.currentTarget as HTMLInputElement).dataset.userEdited = '1';
});
document.getElementById('coordinator-discoverable')?.addEventListener('change', caughtOperationError => {
    (caughtOperationError.currentTarget as HTMLInputElement).dataset.userEdited = '1';
});

// Handle click events from the save coordinator button.
saveCoordinatorButton?.addEventListener('click', async () => {
    saveCoordinatorButton.disabled = true;
    try {
        const workspaceWantsCoordinator = isCoordinatorRole();
        if (workspaceWantsCoordinator) {
            // Resolve the custom name before updating its view.
            const customNameEl = document.querySelector<HTMLInputElement>('#coordinator-custom-name');
            const workspaceDiscoverableEl = document.querySelector<HTMLInputElement>('#coordinator-discoverable');
            await SetCoordinatorOptions(
                customNameEl?.value ?? '',
                workspaceDiscoverableEl?.checked ?? true,
                2,
            );
            if (customNameEl) delete customNameEl.dataset.userEdited;
            if (workspaceDiscoverableEl) delete workspaceDiscoverableEl.dataset.userEdited;
        }
        await ConfigureCoordinatorConnection(workspaceWantsCoordinator, coordinatorAddressInput?.value ?? '', pairingCodeInput?.value ?? '');
        if (workspaceWantsCoordinator && document.querySelector<HTMLInputElement>('#coordinator-auto-pair')?.checked) {
            await StartCoordinatorPairing().catch(() => undefined);
        }
        registrationSettingsEdited = false;
        showsDiscoveryResults = false;
        // Find old discovery results to clear after the connection changes.
        const searchResultsContainer = document.getElementById('coordinator-search-results');
        if (searchResultsContainer) searchResultsContainer.replaceChildren();
        await refreshRegistrationStatus();
    } catch (workspaceConfigurationError) {
        // Find the status card to report a failed configuration.
        const registrationStatusLabel = document.getElementById('registration-status');
        if (registrationStatusLabel) registrationStatusLabel.textContent = friendlyConnectionError(workspaceConfigurationError);
        showConnectionHelp(workspaceConfigurationError);
    } finally {
        // Update whether the save coordinator button can accept input.
        saveCoordinatorButton.disabled = false;
        renderPairingLockout();
    }
});

startPairingButton?.addEventListener('click', async () => {
    // Save the pairing button's label so it can be restored after the request.
    const originalButtonLabel = startPairingButton.textContent;
    startPairingButton.disabled = true;
    startPairingButton.textContent = 'Creating code...';
    // Report failure through this view’s status text.
    try {
        await StartCoordinatorPairing();
        await refreshPairingStatus();
    } catch (pairingStartError) {
        // Find where to report a pairing start failure.
        const pairingCodeDisplay = document.getElementById('pairing-code-display');
        // Find the timer label to show pairing feedback.
        const workspacePairingCountdown = document.getElementById('pairing-countdown');
        if (pairingCodeDisplay) pairingCodeDisplay.textContent = 'Cannot create code';
        if (workspacePairingCountdown) workspacePairingCountdown.textContent = friendlyConnectionError(pairingStartError);
    } finally {
        // Update whether the start pairing button can accept input.
        startPairingButton.disabled = false;
        startPairingButton.textContent = originalButtonLabel;
    }
});

document.getElementById('registered-devices-button')?.addEventListener('click', async () => {
    // Find the refresh action in the registered devices section.
    const workspaceRefreshButton = document.querySelector<HTMLButtonElement>('#registered-devices-button');
    // Find the label that changes while the device list refreshes.
    const workspaceRefreshLabel = workspaceRefreshButton?.querySelector<HTMLElement>('.refresh-label');
    // Find the registered peer list to redraw with the new results.
    const workspaceDevicesContainer = document.getElementById('connected-devices');
    // Find where device refresh progress and errors are announced.
    const refreshStatusElement = document.getElementById('registered-devices-status');
    if (workspaceRefreshButton) {
        workspaceRefreshButton.disabled = true;
        // Apply the is refreshing style for this state.
        workspaceRefreshButton.classList.add('is-refreshing');
    }
    if (workspaceRefreshLabel) workspaceRefreshLabel.textContent = 'Refreshing...';
    if (refreshStatusElement) refreshStatusElement.textContent = '· Checking coordinator...';
    workspaceDevicesContainer?.classList.add('is-refreshing');

    showsDiscoveryResults = false;
    // Clear discovery output so this view shows registered peer results.
    const searchResultsContainer = document.getElementById('coordinator-search-results');
    if (searchResultsContainer) searchResultsContainer.replaceChildren();

    // Record the start time to keep refresh feedback visible long enough to notice.
    const refreshStartedAt = Date.now();
    try {
        if (hasWailsGo()) {
            // Check registration before asking for the coordinator's peer list.
            const workspaceRegistrationStatus = await GetRegistrationStatus();
            // Refresh the local registration details alongside the peer list.
            const registrationStatusLabel = document.getElementById('registration-status');
            if (registrationStatusLabel) renderRegistrationStatus(registrationStatusLabel, workspaceRegistrationStatus);
            if (!workspaceRegistrationStatus.configured || !workspaceRegistrationStatus.registered) {
                // Pass the current peer results to the device list renderer.
                renderRegisteredDevices([]);
            } else {
                // Read the latest registered peers from Go.
                const workspaceRegisteredDevices = await GetRegisteredDevices();
                renderRegisteredDevices(workspaceRegisteredDevices);
            }
        }
        // Measure refresh time to decide how long the loading state should remain visible.
        const workspaceElapsedMilliseconds = Date.now() - refreshStartedAt;
        if (workspaceElapsedMilliseconds < 350) {
            await new Promise(workspaceResolveValue => window.setTimeout(workspaceResolveValue, 350 - workspaceElapsedMilliseconds));
        }
        if (refreshStatusElement) {
            refreshStatusElement.textContent = `· Updated ${new Date().toLocaleTimeString([], { hour: 'numeric', minute: '2-digit', second: '2-digit' })}`;
        }
    } catch (workspaceRefreshError) {
        if (refreshStatusElement) refreshStatusElement.textContent = `· Refresh failed: ${friendlyConnectionError(workspaceRefreshError)}`;
    } finally {
        workspaceDevicesContainer?.classList.remove('is-refreshing');
        if (workspaceRefreshButton) {
            // Update whether the workspace refresh button can accept input.
            workspaceRefreshButton.disabled = false;
            workspaceRefreshButton.classList.remove('is-refreshing');
        }
        if (workspaceRefreshLabel) workspaceRefreshLabel.textContent = 'Refresh';
    }
});

// Rabindra Neupane
// Track selected files independently of which rows are visible.
const selectedFileNames = new Set<string>();
let workspaceSelectionSource = 'Synced Files';
// Find the sidebar text used for immediate transfer updates.
const recentFileActivity = document.getElementById('recent-activity');
// Find the collapsible area for raw transfer errors.
const transferErrorDetails = document.querySelector<HTMLDetailsElement>('#transfer-error-details');
// Find the element that holds the raw error text.
const transferErrorText = document.querySelector<HTMLElement>('#transfer-error-text');

let transferInProgress = false;
let workspaceTransferPaused = false;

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
const workspaceTransferQueue = document.querySelector<HTMLDetailsElement>('#transfer-queue');
// Find the label that shows the number of jobs.
const transferQueueCount = document.querySelector<HTMLElement>('#transfer-queue-count');
// Find where each queued job's current state is listed.
const transferQueueList = document.querySelector<HTMLUListElement>('#transfer-queue-list');
let transferQueueEntries: TransferQueueEntry[] = [];
// Keep completed, failed, and cancelled transfers from this session, newest first.
const workspaceRecentTransfers: TransferQueueEntry[] = [];
let activeOutgoingTransfer: (Pick<TransferProgressEvent, 'fileName' | 'address'> & {
    cancellation?: Promise<boolean>;
    lastProgress?: TransferProgressEvent;
}) | null = null;

// Formats byte totals so live transfer details stay readable for large files.
function formatTransferBytes(workspaceByteCount: number): string {
    // Format progress in bytes, KiB, or MiB as the amount grows.
    if (workspaceByteCount < 1024) return `${workspaceByteCount} B`;
    if (workspaceByteCount < 1024 * 1024) return `${Math.round(workspaceByteCount / 1024)} KiB`;
    return `${(workspaceByteCount / (1024 * 1024)).toFixed(1)} MiB`;
}

// Displays one backend progress update in the compact transfer panel.
function renderTransferProgress(reportTransferProgress: TransferProgressEvent) {
    // Ignore queued events after the send finishes and updates from background sync.
    if (activeOutgoingTransfer?.fileName !== reportTransferProgress.fileName || activeOutgoingTransfer.address !== reportTransferProgress.address || activeOutgoingTransfer.cancellation) return;
    // Remember the previous update for comparisons between progress events.
    const workspacePreviousProgress = activeOutgoingTransfer.lastProgress;
    activeOutgoingTransfer.lastProgress = reportTransferProgress;
    // Show prepared bytes before sending begins and sent bytes afterward.
    const transferProgressPreparing = reportTransferProgress.phase === 'Preparing';
    // Use the byte counter that matches the current phase.
    const workspaceCompletedBytes = transferProgressPreparing ? reportTransferProgress.bytesPrepared ?? 0 : reportTransferProgress.bytesSent;
    // Calculate the percent from bytes when available and chunks otherwise.
    const transferProgressPercent = reportTransferProgress.totalBytes > 0
        ? Math.min(100, Math.round((workspaceCompletedBytes / reportTransferProgress.totalBytes) * 100))
        : reportTransferProgress.totalChunks > 0 ? Math.min(100, Math.round((reportTransferProgress.chunksSent / reportTransferProgress.totalChunks) * 100)) : 0;
    if (transferProgressPanel) transferProgressPanel.hidden = false;
    if (transferProgressList) transferProgressList.hidden = false;
    if (cancelTransferButton) cancelTransferButton.disabled = false;
    if (pauseTransferButton && reportTransferProgress.phase !== 'Sending chunks') pauseTransferButton.disabled = true;
    if (pauseTransferButton && reportTransferProgress.phase === 'Sending chunks' && workspacePreviousProgress?.phase !== reportTransferProgress.phase) pauseTransferButton.disabled = false;
    if (transferProgressTitle) transferProgressTitle.textContent = `${reportTransferProgress.phase}: ${reportTransferProgress.fileName}`;
    if (transferProgressDetail) {
        if (transferProgressPreparing) {
            // Name the step currently preparing the file.
            const transferProgressStep = reportTransferProgress.preparationStep ?? 'Starting transfer';
            transferProgressDetail.textContent = reportTransferProgress.totalBytes > 0
                ? `${transferProgressStep} · ${formatTransferBytes(workspaceCompletedBytes)} of ${formatTransferBytes(reportTransferProgress.totalBytes)}`
                : transferProgressStep;
        } else {
            transferProgressDetail.textContent = reportTransferProgress.totalChunks > 0
                ? `${reportTransferProgress.chunksSent} of ${reportTransferProgress.totalChunks} chunks · ${formatTransferBytes(reportTransferProgress.bytesSent)} of ${formatTransferBytes(reportTransferProgress.totalBytes)}`
                : `${formatTransferBytes(reportTransferProgress.bytesSent)} transferred`;
        }
    }
    if (transferProgressBar) transferProgressBar.style.width = `${transferProgressPercent}%`;
    if (transferProgressTrack) transferProgressTrack.setAttribute('aria-valuenow', String(transferProgressPercent));
    if (workspacePreviousProgress && workspacePreviousProgress.phase !== reportTransferProgress.phase && recentFileActivity) {
        recentFileActivity.textContent = `${reportTransferProgress.fileName}: ${reportTransferProgress.phase}.`;
    }
}

// Renders recent results and waiting transfers in the dock's expandable list.
function renderTransferQueue() {
    // Show waiting files as separate cards below the active transfer.
    renderQueuedTransfers();
    if (!workspaceTransferQueue || !transferQueueList || !transferQueueCount) return;
    const workspaceEntriesValue = [...workspaceRecentTransfers, ...transferQueueEntries];
    // Update the visibility of the workspace transfer queue for the current view.
    workspaceTransferQueue.hidden = workspaceEntriesValue.length === 0;
    transferQueueCount.textContent = workspaceEntriesValue.length === 1 ? '1 transfer' : `${workspaceEntriesValue.length} transfers`;
    // Keep the user's scroll position as transfer results arrive.
    const workspaceScrollTop = transferQueueList.scrollTop;
    transferQueueList.replaceChildren(...workspaceEntriesValue.map(workspaceQueueEntry => {
        // Create one list item for each transfer in the summary.
        const currentListItem = document.createElement('li');
        // Create the label that identifies the queued file.
        const currentDisplayName = document.createElement('span');
        // Create the label for this job's current state.
        const createElementState = document.createElement('span');
        currentDisplayName.textContent = workspaceQueueEntry.label;
        currentDisplayName.title = workspaceQueueEntry.label;
        // Display the new state text without interpreting it as markup.
        createElementState.textContent = workspaceQueueEntry.state;
        currentListItem.append(currentDisplayName, createElementState);
        return currentListItem;
    }));
    transferQueueList.scrollTop = workspaceScrollTop;
}

// Displays one progress card per waiting file while keeping the active card at the top.
function renderQueuedTransfers() {
    if (!transferProgressList || !queuedTransferCards) return;
    // Build waiting cards only for files that have not started.
    const queuedTransfersWaiting = transferQueueEntries.filter(currentListEntry => currentListEntry.state === 'Queued');
    queuedTransferCards.replaceChildren(...queuedTransfersWaiting.map(queuedTransfersEntry => {
        // Create a waiting card for this queued transfer.
        const createElementCard = document.createElement('div');
        createElementCard.className = 'transfer-progress-panel transfer-progress-panel-queued';
        // Group the file name and queue status.
        const createElementCopy = document.createElement('div');
        createElementCopy.className = 'transfer-progress-copy';
        // Show the name that identifies this queued transfer.
        const createElementTitle = document.createElement('strong');
        createElementTitle.textContent = queuedTransfersEntry.label;
        createElementTitle.title = queuedTransfersEntry.label;
        // Label the card as waiting to start.
        const currentPeerStatus = document.createElement('span');
        currentPeerStatus.textContent = 'Queued';
        // Draw the track for the queued progress card.
        const createElementTrack = document.createElement('div');
        createElementTrack.className = 'transfer-progress-track';
        createElementCopy.append(createElementTitle, currentPeerStatus);
        // Place the copy inside the card.
        createElementCard.append(createElementCopy, createElementTrack);
        return createElementCard;
    }));
    transferProgressList.hidden = queuedTransfersWaiting.length === 0 && transferProgressPanel?.hidden !== false;
}

// Updates one queue item after its transfer state changes.
function setQueueState(visibleDisplayLabel: string, queueStateState: Exclude<TransferQueueEntry['state'], 'Queued'>) {
    // Find the active or waiting job before changing its state.
    const workspaceQueueIndex = transferQueueEntries.findIndex(currentListEntry => currentListEntry.label === visibleDisplayLabel);
    const workspaceQueueEntry = transferQueueEntries[workspaceQueueIndex];
    if (!workspaceQueueEntry) return;
    workspaceQueueEntry.state = queueStateState;
    // Move finished jobs to the front of the session history.
    if (queueStateState !== 'Sending') {
        transferQueueEntries.splice(workspaceQueueIndex, 1);
        workspaceRecentTransfers.unshift(workspaceQueueEntry);
    }
    // Display the current queued and active transfers together.
    renderTransferQueue();
}

// Rabindra Neupane
// Disables transfer action buttons while a sync, pull, or recovery is running.
function setTransferBusy(workspaceIsBusy: boolean) {
    // Store whether a transfer is busy before updating the dock controls.
    transferInProgress = workspaceIsBusy;
    if (!workspaceIsBusy) {
        workspaceTransferPaused = false;
        if (pauseTransferButton) pauseTransferButton.textContent = 'Pause';
        if (pauseTransferButton) pauseTransferButton.disabled = true;
        if (cancelTransferButton) cancelTransferButton.disabled = true;
    }
    // Recalculate the available transfer actions from the current state.
    updateTransferActions();
}

// Find the control that syncs changes automatically.
const autoSyncCheckbox = document.querySelector<HTMLInputElement>('#auto-sync-toggle');
// Find the label that shows the current chunk size.
const chunkSizeReadout = document.getElementById('chunk-size-readout');
// Collect the buttons that change chunk sizes.
const workspaceChunkPills = Array.from(document.querySelectorAll<HTMLButtonElement>('#chunk-size-pills .chunk-pill'));
// Find the action that fetches selected files from one peer.
const pullFileButton = document.querySelector<HTMLButtonElement>('#pull-file-button');
// Find the action that rebuilds and checks files from cached chunks.
const reconstructFileButton = document.querySelector<HTMLButtonElement>('#reconstruct-file-button');

// Updates action availability so the next required step is clear before a transfer starts.
function updateTransferActions() {
    // Check whether there is at least one file or folder selected.
    const hasSelectedFiles = selectedFileNames.size > 0;
    // Check whether a sync destination has been set.
    const workspaceHasDestination = Boolean(selectedDeviceAddress);
    // Require a single target for operations that read from a peer.
    const hasSpecificDestination = workspaceHasDestination && selectedDeviceID !== '__all__';
    // Require registration, selected files, and a destination before sending.
    const workspaceCanTransfer = !transferInProgress && isRegistryReady && hasSelectedFiles && workspaceHasDestination;
    // Enable pulling only while connected, idle, and pointed at one peer.
    const workspaceCanPull = !transferInProgress && isRegistryReady && hasSelectedFiles && hasSpecificDestination;
    // Allow local reconstruction when selected files are idle.
    const workspaceCanReconstruct = !transferInProgress && hasSelectedFiles;
    // Describe each action and explain why it may be unavailable.
    const workspaceActionStates: Array<[string, boolean, string]> = [
        ['sync-now-button', workspaceCanTransfer, workspaceCanTransfer ? 'Sync the selected files' : 'Select file(s), connect this device, and choose an online destination'],
        ['send-whole-file-button', workspaceCanTransfer, workspaceCanTransfer ? 'Send the selected files as whole-file benchmarks' : 'Select file(s), connect this device, and choose an online destination'],
        ['pull-file-button', workspaceCanPull, workspaceCanPull ? 'Pull selected files from the chosen peer' : 'Select file(s) and one specific online peer'],
        ['reconstruct-file-button', workspaceCanReconstruct, workspaceCanReconstruct ? 'Reconstruct and verify selected files' : 'Select file(s) to reconstruct and verify']
    ];
    // Apply the availability and hint for each transfer action.
    for (const [workspaceButtonID, transferActionsEnabled, transferActionsHint] of workspaceActionStates) {
        // Find the action being updated in the transfer controls.
        const workspaceActionButton = document.querySelector<HTMLButtonElement>(`#${workspaceButtonID}`);
        if (!workspaceActionButton) continue;
        workspaceActionButton.disabled = !transferActionsEnabled;
        workspaceActionButton.title = transferActionsHint;
    }
    if (autoSyncCheckbox) {
        // Auto-sync can watch future changes before a file or destination is selected.
        autoSyncCheckbox.disabled = !hasWailsGo();
        const transferActionsTooltip = hasSpecificDestination
            ? 'Enable auto-sync for the selected device'
            : 'Enable auto-sync for all online peers';
        autoSyncCheckbox.title = transferActionsTooltip;
        const visibleDisplayLabel = autoSyncCheckbox.labels?.[0];
        if (visibleDisplayLabel) visibleDisplayLabel.title = transferActionsTooltip;
    }
}

let currentChunkBytes = 4096;

function formatChunkLabel(chunkSizeBytes: number): string {
    if (chunkSizeBytes >= 1024 * 1024) {
        const chunkLabelMib = chunkSizeBytes / (1024 * 1024);
        return `${Number.isInteger(chunkLabelMib) ? chunkLabelMib : chunkLabelMib.toFixed(1)} MiB`;
    }
    if (chunkSizeBytes >= 1024) {
        const chunkLabelKib = chunkSizeBytes / 1024;
        return `${Number.isInteger(chunkLabelKib) ? chunkLabelKib : chunkLabelKib.toFixed(1)} KiB`;
    }
    return `${chunkSizeBytes} B`;
}

// Rabindra Neupane
// Highlights the active chunk size pill and updates the KiB readout label.
function updateChunkLabel(chunkSizeBytes: number) {
    const chunkLabelChanged = chunkSizeBytes !== currentChunkBytes;
    currentChunkBytes = chunkSizeBytes;
    // Show the active chunk size in KiB.
    if (chunkSizeReadout) chunkSizeReadout.textContent = `Chunk: ${formatChunkLabel(chunkSizeBytes)}`;
    workspaceChunkPills.forEach(workspaceChunkPill => {
        workspaceChunkPill.classList.toggle('is-active', Number(workspaceChunkPill.dataset.chunkSize) === chunkSizeBytes);
    });
    if (chunkLabelChanged) {
        // Reload the workspace listing from the file state on disk.
        void refreshSyncedFiles();
    }
}

// Rabindra Neupane
// Saves the selected fixed chunk size on the Go backend.
async function applyChunkSize(chunkSizeBytes: number) {
    // Save the new chunk size before updating the frontend display.
    try {
        await SetChunkSize(chunkSizeBytes);
        updateChunkLabel(chunkSizeBytes);
        window.dispatchEvent(new CustomEvent('filesync-settings-changed'));
        if (recentFileActivity) recentFileActivity.textContent = `Fixed chunk size set to ${chunkSizeBytes} bytes (${Math.round(chunkSizeBytes / 1024)} KiB).`;
    } catch (chunkSizeError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot update chunk size: ${chunkSizeError}`;
    }
}

// Rabindra Neupane
// Sends the auto-sync toggle state and current target peer to Go.
async function persistAutoSync() {
    if (!autoSyncCheckbox || !hasWailsGo()) return;
    // Use the existing all-peers target when the workspace has no selected device.
    const workspaceSyncTarget = selectedDeviceID === '__all__' ? 'all' : (selectedDeviceAddress ?? 'all');
    try {
        await SetAutoSync(autoSyncCheckbox.checked, workspaceSyncTarget);
    } catch (autoSyncError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not update auto-sync: ${autoSyncError}`;
    }
}

autoSyncCheckbox?.addEventListener('change', () => { void persistAutoSync(); });
workspaceChunkPills.forEach(workspaceChunkPill => {
    workspaceChunkPill.addEventListener('click', () => { void applyChunkSize(Number(workspaceChunkPill.dataset.chunkSize)); });
});

// Rabindra Neupane
// Reloads chunk size and auto-sync controls whenever Settings modifies them.
async function refreshWorkspaceSettings() {
    if (!hasWailsGo()) return;
    try {
        // Read both sync preferences before refreshing the dock controls.
        const [activeChunkSize, autoSyncEnabled] = await Promise.all([GetChunkSize(), GetAutoSync()]);
        updateChunkLabel(activeChunkSize);
        if (autoSyncCheckbox) autoSyncCheckbox.checked = autoSyncEnabled;
    } catch {
        // Ignore startup sync while backend warms up.
    }
}

void refreshWorkspaceSettings();
window.addEventListener('filesync-settings-changed', () => { void refreshWorkspaceSettings(); });

// Rabindra Neupane
// Find the action that sends only the chunks the receiver needs.
const syncNowButton = document.querySelector<HTMLButtonElement>('#sync-now-button');
// Find the benchmark action that sends the complete file.
const wholeFileButton = document.querySelector<HTMLButtonElement>('#send-whole-file-button');

// Dismiss diagnostics on an outside press while leaving controls inside the popup usable.
const workspaceTransferDiagnostics = document.querySelector<HTMLDetailsElement>('#transfer-diagnostics');
document.addEventListener('pointerdown', currentBrowserEvent => {
    if (workspaceTransferDiagnostics?.open && currentBrowserEvent.target instanceof Node && !workspaceTransferDiagnostics.contains(currentBrowserEvent.target)) {
        workspaceTransferDiagnostics.open = false;
    }
}, { capture: true });
// Handle keydown events from the workspace transfer diagnostics.
workspaceTransferDiagnostics?.addEventListener('keydown', currentBrowserEvent => {
    // Return keyboard focus to the toggle when Escape closes the popup.
    if (currentBrowserEvent.key === 'Escape' && workspaceTransferDiagnostics.open) {
        workspaceTransferDiagnostics.open = false;
        workspaceTransferDiagnostics.querySelector('summary')?.focus();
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

    let workspaceDestinationTargets: { id: string; name: string; address: string }[] = [];
    // Report failure through this view’s status text.
    try {
        // Recheck peer availability before starting the queued transfers.
        const workspaceRegisteredDevices = await GetRegisteredDevices();
        if (selectedDeviceID === '__all__') {
            workspaceDestinationTargets = workspaceRegisteredDevices
                .filter(registeredPeerDevice => registeredPeerDevice.online && registeredPeerDevice.id !== localNodeDeviceID)
                .map(selectedFilesDevice => ({ id: selectedFilesDevice.id, name: selectedFilesDevice.name || selectedFilesDevice.id, address: listedDeviceAddress(selectedFilesDevice) }));
            if (workspaceDestinationTargets.length === 0) {
                if (recentFileActivity) recentFileActivity.textContent = 'No online peers are available.';
                // Reload status from the backend so the view reflects the current connection.
                await refreshRegistrationStatus();
                return;
            }
        } else if (selectedDeviceID) {
            // Match the current destination against the freshly loaded peer list.
            const workspaceSelectedDevice = workspaceRegisteredDevices.find(workspaceDeviceValue => workspaceDeviceValue.id === selectedDeviceID);
            if (!workspaceSelectedDevice?.online) {
                selectedDeviceID = null;
                selectedDeviceAddress = null;
                if (recentFileActivity) {
                    // Display the new recent file activity text without interpreting it as markup.
                    recentFileActivity.textContent = 'The selected device is offline. Refresh the device list and choose an online device.';
                }
                await refreshRegistrationStatus();
                return;
            }
            workspaceDestinationTargets = [{ id: workspaceSelectedDevice.id, name: workspaceSelectedDevice.name || workspaceSelectedDevice.id, address: listedDeviceAddress(workspaceSelectedDevice) }];
        } else {
            workspaceDestinationTargets = [{ id: '', name: selectedDeviceAddress, address: selectedDeviceAddress }];
        }
    } catch (deviceLookupError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot verify the selected device: ${friendlyConnectionError(deviceLookupError)}`;
        return;
    }

    // Resolve folder selections to the regular files they contain.
    const fileNamesTransfer = expandSelectedPaths();
    if (fileNamesTransfer.length === 0) {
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
    const workspaceTransferOutcomes: string[] = [];
    // Keep raw failures for the technical details area.
    const workspaceTechnicalErrors: string[] = [];
    workspaceTransferPaused = false;
    transferQueueEntries = workspaceDestinationTargets.flatMap(workspaceTargetPeer => fileNamesTransfer.map(workspaceFileName => ({
        label: workspaceDestinationTargets.length > 1 ? `${workspaceFileName} → ${workspaceTargetPeer.name}` : workspaceFileName,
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
        for (const selectedTargetPeer of workspaceDestinationTargets) {
            // Include the peer name in activity when sending to several devices.
            const workspacePeerPrefix = workspaceDestinationTargets.length > 1 ? `[${selectedTargetPeer.name}] ` : '';
            // Process individual files in order for this destination.
            for (const [workspaceFileIndex, deviceFileName] of fileNamesTransfer.entries()) {
                // Name the job so the same file can appear once per destination.
                const workspaceQueueLabel = workspaceDestinationTargets.length > 1 ? `${deviceFileName} → ${selectedTargetPeer.name}` : deviceFileName;
                setQueueState(workspaceQueueLabel, 'Sending');
                if (recentFileActivity) recentFileActivity.textContent = [...workspaceTransferOutcomes, `${workspacePeerPrefix}${workspaceFileIndex + 1}/${fileNamesTransfer.length}: ${wholeFileMode ? 'Sending' : 'Syncing'} ${deviceFileName}...`].join('\n');
                // Track the active file and endpoint so pause and cancel apply to this job.
                const workspaceOutgoingTransfer: NonNullable<typeof activeOutgoingTransfer> = { fileName: deviceFileName, address: selectedTargetPeer.address };
                activeOutgoingTransfer = workspaceOutgoingTransfer;
                workspaceTransferPaused = false;
                if (pauseTransferButton) {
                    // Display the new pause transfer button text without interpreting it as markup.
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
                    const outgoingSyncResult = wholeFileMode ? await SendWholeFileToPeer(selectedTargetPeer.address, deviceFileName) : await SyncFileWithPeer(selectedTargetPeer.address, deviceFileName);
                    if (outgoingSyncResult.keepLocal) {
                        workspaceTransferOutcomes.push(`${workspacePeerPrefix}${deviceFileName}: receiver kept its newer version. Use "Pull Selected from Peer" to fetch it.`);
                    } else if (outgoingSyncResult.conflictFile) {
                        workspaceTransferOutcomes.push(`${workspacePeerPrefix}Conflict for ${deviceFileName}. Receiver kept its file; incoming copy: ${outgoingSyncResult.conflictFile}`);
                    } else {
                        // Summarize the verified transfer using the metrics for its mode.
                        const workspaceResultSummary = wholeFileMode ? 'Whole file verified on receiver.'
                            : `Verified on receiver. Sent ${outgoingSyncResult.chunksSent} of ${outgoingSyncResult.totalChunks} chunks (${outgoingSyncResult.chunkBytesSent} bytes of chunk data; excludes metadata and HTTP overhead).`;
                        workspaceTransferOutcomes.push(`${workspacePeerPrefix}${deviceFileName}: ${workspaceResultSummary}${outgoingSyncResult.baseUpdated ? '' : ' Local file changed during transfer; latest edits are not confirmed synced.'}`);
                    }
                    setQueueState(workspaceQueueLabel, 'Complete');
                } catch (workspaceTransferError) {
                    // Handle cancellation separately so it is not shown as a failed transfer.
                    if (await workspaceOutgoingTransfer.cancellation) {
                        workspaceTransferOutcomes.push(`${workspacePeerPrefix}${deviceFileName}: transfer cancelled.`);
                        setQueueState(workspaceQueueLabel, 'Cancelled');
                    } else {
                        workspaceTransferOutcomes.push(`${workspacePeerPrefix}Failed to ${wholeFileMode ? 'send' : 'sync'} ${deviceFileName}: ${friendlyTransferError(workspaceTransferError)}`);
                        workspaceTechnicalErrors.push(`${workspacePeerPrefix}${deviceFileName}: ${String(workspaceTransferError ?? 'Unknown transfer error')}`);
                        setQueueState(workspaceQueueLabel, 'Failed');
                    }
                } finally {
                    // Finish the cancellation call before the next file can become active.
                    await workspaceOutgoingTransfer.cancellation;
                    // Clear this file's progress as soon as its send completes or stops.
                    activeOutgoingTransfer = null;
                    if (transferProgressPanel) transferProgressPanel.hidden = true;
                    renderQueuedTransfers();
                }
            }
        }
        // Reload the workspace listing from the file state on disk.
        await refreshSyncedFiles();
    } finally {
        setTransferBusy(false);
        if (buttonLabelElement) buttonLabelElement.textContent = originalButtonLabel;
        if (recentFileActivity) recentFileActivity.textContent = workspaceTransferOutcomes.join('\n');
        if (workspaceTechnicalErrors.length > 0 && transferErrorDetails && transferErrorText) {
            // Display the new transfer error text text without interpreting it as markup.
            transferErrorText.textContent = workspaceTechnicalErrors.join('\n');
            transferErrorDetails.hidden = false;
        }
    }
}

// Pauses or resumes the active incremental transfer on the backend.
pauseTransferButton?.addEventListener('click', async () => {
    // Capture the active transfer before sending its pause or resume request.
    const workspaceOutgoingTransfer = activeOutgoingTransfer;
    if (!workspaceOutgoingTransfer || workspaceOutgoingTransfer.cancellation) return;
    // Switch to the opposite pause state for this transfer.
    const nextPausedState = !workspaceTransferPaused;
    pauseTransferButton.disabled = true;
    try {
        await SetTransferPaused(nextPausedState);
        if (activeOutgoingTransfer !== workspaceOutgoingTransfer || workspaceOutgoingTransfer.cancellation) return;
        workspaceTransferPaused = nextPausedState;
        // Display the new pause transfer button text without interpreting it as markup.
        pauseTransferButton.textContent = workspaceTransferPaused ? 'Resume' : 'Pause';
        if (transferProgressDetail) transferProgressDetail.textContent = workspaceTransferPaused ? 'Transfer paused. Resume when ready.' : 'Transfer resumed.';
        if (recentFileActivity) recentFileActivity.textContent = `${workspaceOutgoingTransfer.fileName}: transfer ${workspaceTransferPaused ? 'paused' : 'resumed'}.`;
    } catch (workspacePauseError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot change transfer state: ${friendlyTransferError(workspacePauseError)}`;
    } finally {
        if (activeOutgoingTransfer === workspaceOutgoingTransfer) pauseTransferButton.disabled = Boolean(workspaceOutgoingTransfer.cancellation);
    }
});

// Cancels only the file currently sending and leaves the rest of the queue in place.
cancelTransferButton?.addEventListener('click', async () => {
    // Capture the active transfer so its cancel action cannot target another file.
    const workspaceOutgoingTransfer = activeOutgoingTransfer;
    if (!workspaceOutgoingTransfer || workspaceOutgoingTransfer.cancellation) return;
    cancelTransferButton.disabled = true;
    // Keep the active card visible until local work and any rollback have stopped.
    if (pauseTransferButton) pauseTransferButton.disabled = true;
    if (transferProgressTitle) transferProgressTitle.textContent = `Cancelling: ${workspaceOutgoingTransfer.fileName}`;
    if (transferProgressDetail) transferProgressDetail.textContent = 'Waiting for this file to stop…';
    if (recentFileActivity) recentFileActivity.textContent = `${workspaceOutgoingTransfer.fileName}: cancelling transfer…`;
    workspaceOutgoingTransfer.cancellation = CancelActiveTransfer().catch(workspaceCancelError => {
        if (recentFileActivity) recentFileActivity.textContent = `${workspaceOutgoingTransfer.fileName}: could not cancel transfer. ${friendlyTransferError(workspaceCancelError)}`;
        return false;
    });
    if (!await workspaceOutgoingTransfer.cancellation && activeOutgoingTransfer === workspaceOutgoingTransfer) {
        workspaceOutgoingTransfer.cancellation = undefined;
        // Read the last progress update before restoring the card's controls.
        const workspaceLastProgress = workspaceOutgoingTransfer.lastProgress;
        if (workspaceLastProgress) {
            renderTransferProgress(workspaceLastProgress);
            if (pauseTransferButton) pauseTransferButton.disabled = workspaceLastProgress.phase !== 'Sending chunks';
        }
    }
});

// Handle click events from the pull file button.
pullFileButton?.addEventListener('click', async () => {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0 || !selectedDeviceAddress || selectedDeviceID === '__all__') {
        if (recentFileActivity) recentFileActivity.textContent = 'Select file(s) and one specific online peer to pull from.';
        return;
    }
    // Expand selected folders to the files that can be pulled.
    const filesToPull = expandSelectedPaths();
    if (filesToPull.length === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'The selected folder has no files to pull.';
        return;
    }
    setTransferBusy(true);
    // Collect a separate result for each requested file.
    const workspacePullOutcomes: string[] = [];
    try {
        // Fetch each requested file and record its outcome.
        for (const workspaceFileName of filesToPull) {
            try {
                // Ask the selected peer for this file and read the verified result.
                const workspacePullResult = await PullFileFromPeer(selectedDeviceAddress, workspaceFileName);
                if (workspacePullResult.keepLocal) workspacePullOutcomes.push(`Pull ${workspaceFileName}: local version is already newer.`);
                else if (workspacePullResult.conflictFile) workspacePullOutcomes.push(`Pull ${workspaceFileName}: conflict preserved at ${workspacePullResult.conflictFile}.`);
                else workspacePullOutcomes.push(`Pulled ${workspaceFileName}: fetched ${workspacePullResult.chunksSent}/${workspacePullResult.totalChunks} chunks (${workspacePullResult.chunkBytesSent} bytes).`);
            } catch (workspacePullError) {
                workspacePullOutcomes.push(`Pull ${workspaceFileName} failed: ${friendlyTransferError(workspacePullError)}`);
            }
        }
        await refreshSyncedFiles();
    } finally {
        setTransferBusy(false);
        if (recentFileActivity) recentFileActivity.textContent = workspacePullOutcomes.join('\n');
    }
});

// Handle click events from the reconstruct file button.
reconstructFileButton?.addEventListener('click', async () => {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'Select file(s) to reconstruct and verify.';
        return;
    }
    // Expand selected folders before reconstructing their files.
    const filesToReconstruct = expandSelectedPaths();
    if (filesToReconstruct.length === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'The selected folder has no files to reconstruct.';
        return;
    }
    setTransferBusy(true);
    // Collect the reconstruction result from each selected file.
    const workspaceReconstructOutcomes: string[] = [];
    try {
        // Rebuild each selected file from its cached chunks.
        for (const workspaceFileName of filesToReconstruct) {
            try {
                await ReconstructStoredFileContents(workspaceFileName);
                workspaceReconstructOutcomes.push(`Reconstructed and verified ${workspaceFileName} in Reconstructed Files.`);
            } catch (workspaceReconstructError) {
                workspaceReconstructOutcomes.push(`Reconstruct ${workspaceFileName} failed: ${workspaceReconstructError}`);
            }
        }
    } finally {
        setTransferBusy(false);
        if (recentFileActivity) recentFileActivity.textContent = workspaceReconstructOutcomes.join('\n');
    }
});

// Handle click events from the sync now button.
syncNowButton?.addEventListener('click', () => { void transferSelectedFiles(false); });
wholeFileButton?.addEventListener('click', () => { void transferSelectedFiles(true); });

// Rabindra Neupane
// File picker implementation: Nisham Karki. Working-folder selection: Rabindra Neupane.
const selectFileButton = document.querySelector<HTMLButtonElement>('#select-file-button');
// Find the field used to search by file name.
const fileSearchInput = document.querySelector<HTMLInputElement>('#file-search-input');
// Find the filter for sync status.
const fileFilterInput = document.querySelector<HTMLSelectElement>('#file-status-filter-input');
// Find the filter for the modified date.
const fileDateInput = document.querySelector<HTMLSelectElement>('#file-date-filter-input');
// Find the filter for file categories.
const fileTypeInput = document.querySelector<HTMLSelectElement>('#file-type-filter-input');
// Find the filter for file sizes.
const fileSizeInput = document.querySelector<HTMLSelectElement>('#file-size-filter-input');
// Find the date range fields shown for the Custom option.
const customDateRange = document.querySelector<HTMLElement>('#custom-date-range');
// Find the first date included in a custom range.
const fileStartInput = document.querySelector<HTMLInputElement>('#file-date-start');
// Find the last date included in a custom range.
const fileEndInput = document.querySelector<HTMLInputElement>('#file-date-end');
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
let leftTargetChecked = true;
let leftAnchorName: string | null = null;
let leftDragActivated = false;
let suppressRowClick = false;

// Add or remove one entry from the active file selection.
function applySelectionState(workspaceEntryName: string, workspaceIsChecked: boolean) {
    if (!workspaceEntryName) return;
    // Update the shared selection before redrawing the checkboxes.
    if (workspaceIsChecked) selectedFileNames.add(workspaceEntryName);
    else selectedFileNames.delete(workspaceEntryName);
    workspaceSelectionSource = 'Synced Files';
    // Recalculate selection totals and the actions that depend on them.
    updateFileSelection();
}

// Finish drag selection and suppress any leftover click.
function finishDragSelection() {
    // Ignore mouse release when no drag selection is active.
    if (!leftDragSelecting) return;
    if (leftDragActivated) suppressRowClick = true;
    leftDragSelecting = false;
    leftAnchorName = null;
    leftDragActivated = false;
    // Clear the is left selecting style when the state ends.
    document.getElementById('synced-file-list')?.classList.remove('is-left-selecting');
}

window.addEventListener('mousemove', workspaceMouseEvent => {
    if (!leftDragSelecting) return;
    // Find what is under the pointer while selecting rows.
    const workspaceHoveredElement = document.elementFromPoint(workspaceMouseEvent.clientX, workspaceMouseEvent.clientY);
    // Match the hovered element to its workspace table row.
    const workspaceHoveredRow = workspaceHoveredElement?.closest<HTMLTableRowElement>('#synced-file-list tr[data-entry-name]');
    // Read the path used to identify this file or folder.
    const workspaceEntryName = workspaceHoveredRow?.dataset.entryName;
    if (!workspaceEntryName) return;
    if (!leftDragActivated && leftAnchorName) {
        if (workspaceEntryName === leftAnchorName) return;
        leftDragActivated = true;
        applySelectionState(leftAnchorName, leftTargetChecked);
    }
    if (leftDragActivated) {
        applySelectionState(workspaceEntryName, leftTargetChecked);
    }
});

// Handle mouseup events from the window.
window.addEventListener('mouseup', workspaceMouseEvent => {
    if (workspaceMouseEvent.button === 0 || leftDragSelecting) finishDragSelection();
});
window.addEventListener('blur', finishDragSelection);

// Clear file/folder selection when clicking blank space in the workspace.
document.getElementById('sync-dashboard-panel')?.addEventListener('click', workspaceClickEvent => {
    if (selectedFileNames.size === 0) return;
    if (suppressRowClick) {
        suppressRowClick = false;
        return;
    }
    // Read the click target to tell whether the file table handled it.
    const selectedTransferTarget = workspaceClickEvent.target as HTMLElement | null;
    if (!selectedTransferTarget) return;
    if (selectedTransferTarget.closest('#synced-file-list tr, #sync-destination-section, .header-actions, .file-table-tools, .folder-breadcrumbs, .file-actions-menu, button, input, select, label, summary, a, [role="menu"], [role="listbox"]')) {
        return;
    }
    selectedFileNames.clear();
    // Recalculate selection totals and the actions that depend on them.
    updateFileSelection();
});

// Check whether any dragged item can be moved to this folder.
function canAcceptDrop(acceptDropPaths: string[], workspaceTargetFolder: string): boolean {
    // Allow at least one valid move and reject drops into an item's own subtree.
    return acceptDropPaths.some(workspaceSourcePath =>
        workspaceSourcePath
        && workspaceSourcePath !== workspaceTargetFolder
        && parentFolderOf(workspaceSourcePath) !== workspaceTargetFolder
        && !workspaceTargetFolder.startsWith(`${workspaceSourcePath}/`),
    );
}

// Return the parent folder for a relative workspace path.
function parentFolderOf(workspaceRelPath: string): string {
    // Find the separator before the final path segment.
    const workspaceSlashIndex = workspaceRelPath.lastIndexOf('/');
    return workspaceSlashIndex > 0 ? workspaceRelPath.slice(0, workspaceSlashIndex) : '';
}

// Return just the name at the end of a workspace path.
function baseNameOf(workspaceRelPath: string): string {
    // Find where the final path segment starts.
    const workspaceSlashIndex = workspaceRelPath.lastIndexOf('/');
    return workspaceSlashIndex >= 0 ? workspaceRelPath.slice(workspaceSlashIndex + 1) : workspaceRelPath;
}

// Expands any selected folders into all regular files inside them for peer transfers.
function expandSelectedPaths(): string[] {
    // Keep each transfer path once even when selections overlap.
    const selectedPathsExpanded = new Set<string>();
    // Record which selected paths represent folders.
    const workspaceDirSet = new Set(allSyncedEntries.filter(currentListEntry => currentListEntry.isDir).map(selectedPathsEntry => selectedPathsEntry.name));
    // Collect descendants into a set so overlapping selections send each file once.
    for (const workspaceSelectedName of selectedFileNames) {
        if (workspaceDirSet.has(workspaceSelectedName)) {
            // Add a slash so files with similar names are excluded.
            const selectedPathsPrefix = `${workspaceSelectedName}/`;
            // Find regular files under this selected folder.
            for (const workspaceEntryValue of allSyncedEntries) {
                if (!workspaceEntryValue.isDir && workspaceEntryValue.name.startsWith(selectedPathsPrefix)) {
                    selectedPathsExpanded.add(workspaceEntryValue.name);
                }
            }
        } else {
            selectedPathsExpanded.add(workspaceSelectedName);
        }
    }
    return [...selectedPathsExpanded];
}

// Move the valid entries and report any failures individually.
async function moveSelectedEntries(sourceRelPaths: string[], targetRelPath: string) {
    // Exclude paths that are already there or would create a folder loop.
    const workspaceMovablePaths = sourceRelPaths.filter(workspaceSourcePath =>
        workspaceSourcePath
        && workspaceSourcePath !== targetRelPath
        && parentFolderOf(workspaceSourcePath) !== targetRelPath
        && !targetRelPath.startsWith(`${workspaceSourcePath}/`),
    );
    if (workspaceMovablePaths.length === 0) return;

    let workspaceMovedCount = 0;
    // Collect any files that could not be moved.
    const workspaceMoveErrors: string[] = [];
    // Record each move separately so the activity can report partial success.
    for (const sourceRelPath of workspaceMovablePaths) {
        try {
            // Move the entry in Go and read its resulting workspace path.
            const workspaceMovedPath = await MoveSyncedEntry(sourceRelPath, targetRelPath);
            if (selectedFileNames.has(sourceRelPath)) {
                selectedFileNames.delete(sourceRelPath);
                selectedFileNames.add(workspaceMovedPath);
            }
            workspaceMovedCount++;
        } catch (workspaceMoveError) {
            workspaceMoveErrors.push(`${baseNameOf(sourceRelPath)}: ${workspaceMoveError}`);
        }
    }
    fileListSignature = '';
    await refreshSyncedFiles();
    if (recentFileActivity) {
        // Use the workspace name when the target is its root.
        const workspaceDestLabel = targetRelPath || 'Synced Files';
        if (workspaceMoveErrors.length > 0 && workspaceMovedCount === 0) {
            recentFileActivity.textContent = `Could not move: ${workspaceMoveErrors.join('; ')}`;
        } else if (workspaceMovedCount === 1) {
            recentFileActivity.textContent = `Moved ${baseNameOf(workspaceMovablePaths[0])} into ${workspaceDestLabel}.`;
        } else if (workspaceMovedCount > 1) {
            recentFileActivity.textContent = `Moved ${workspaceMovedCount} items into ${workspaceDestLabel}.`;
        }
    }
}

// Rebuild the clickable path from the workspace root to the open folder.
function renderFolderBreadcrumbs() {
    // Find where to display the folder navigation.
    const workspaceBreadcrumbNav = document.getElementById('folder-breadcrumbs');
    if (!workspaceBreadcrumbNav) return;
    workspaceBreadcrumbNav.replaceChildren();

    // Start the path with the root folder.
    const folderBreadcrumbsSegments: { label: string; path: string }[] = [{ label: 'Synced Files', path: '' }];
    if (currentFolderPath) {
        let workspaceRunningPath = '';
        // Accumulate the path so each breadcrumb can open its own folder.
        for (const folderBreadcrumbsPart of currentFolderPath.split('/')) {
            workspaceRunningPath = workspaceRunningPath ? `${workspaceRunningPath}/${folderBreadcrumbsPart}` : folderBreadcrumbsPart;
            folderBreadcrumbsSegments.push({ label: folderBreadcrumbsPart, path: workspaceRunningPath });
        }
    }

    folderBreadcrumbsSegments.forEach((folderBreadcrumbsSegment, currentItemIndex) => {
        if (currentItemIndex > 0) {
            // Separate this folder from the preceding breadcrumb.
            const createElementSeparator = document.createElement('span');
            createElementSeparator.className = 'breadcrumb-separator';
            createElementSeparator.appendChild(createLucideIcon(ChevronRight, { size: 13 }));
            // Place the separator inside the workspace breadcrumb navigation.
            workspaceBreadcrumbNav.appendChild(createElementSeparator);
        }
        // Make each folder in the path clickable.
        const workspaceCrumbButton = document.createElement('button');
        workspaceCrumbButton.type = 'button';
        workspaceCrumbButton.className = 'breadcrumb-button';
        if (currentItemIndex === folderBreadcrumbsSegments.length - 1) workspaceCrumbButton.classList.add('is-current');
        // Display the new workspace crumb button text without interpreting it as markup.
        workspaceCrumbButton.textContent = folderBreadcrumbsSegment.label;
        workspaceCrumbButton.dataset.folderPath = folderBreadcrumbsSegment.path;
        workspaceCrumbButton.addEventListener('click', () => {
            currentFolderPath = folderBreadcrumbsSegment.path;
            fileListSignature = '';
            // Reload the workspace listing from the file state on disk.
            void refreshSyncedFiles();
        });
        workspaceCrumbButton.addEventListener('dragover', workspaceDragEvent => {
            if (!canAcceptDrop(draggedEntryPaths, folderBreadcrumbsSegment.path)) return;
            // Handle this interaction in the workspace before the browser applies its default action.
            workspaceDragEvent.preventDefault();
            workspaceCrumbButton.classList.add('is-drop-target');
        });
        workspaceCrumbButton.addEventListener('dragleave', () => {
            // Clear the is drop target style when the state ends.
            workspaceCrumbButton.classList.remove('is-drop-target');
        });
        workspaceCrumbButton.addEventListener('drop', selectedDragEvent => {
            selectedDragEvent.preventDefault();
            workspaceCrumbButton.classList.remove('is-drop-target');
            // Read the dragged path from the browser if the local list is empty.
            const workspaceFallbackPath = selectedDragEvent.dataTransfer?.getData('text/plain') || '';
            // Prefer the full selection stored by the workspace during drag.
            const pathsToMove = draggedEntryPaths.length > 0 ? [...draggedEntryPaths] : (workspaceFallbackPath ? [workspaceFallbackPath] : []);
            draggedEntryPaths = [];
            if (pathsToMove.length > 0) void moveSelectedEntries(pathsToMove, folderBreadcrumbsSegment.path);
        });
        // Place the workspace crumb button inside the workspace breadcrumb navigation.
        workspaceBreadcrumbNav.appendChild(workspaceCrumbButton);
    });
}

// Rabindra Neupane
// Caps the file table scroll height to six visible rows.
function sizeFileList() {
    // Find the viewport that will scroll when rows exceed the visible limit.
    const workspaceScrollViewport = document.querySelector<HTMLElement>('.file-table-scroll');
    // Find the table used to measure the rows.
    const filesTableElement = document.querySelector<HTMLTableElement>('.file-table');
    if (!workspaceScrollViewport || !filesTableElement) return;
    // Read the rendered rows from the table body.
    const workspaceTableRows = filesTableElement.tBodies[0]?.rows;
    if (!workspaceTableRows?.length) {
        workspaceScrollViewport.style.maxHeight = '';
        return;
    }
    // Measure the sixth row to give the remaining files an inner scrollbar.
    const lastVisibleRow = workspaceTableRows[Math.min(6, workspaceTableRows.length) - 1];
    // Measure from the table top through the last row that should be visible.
    const workspaceVisibleHeight = lastVisibleRow.getBoundingClientRect().bottom - filesTableElement.getBoundingClientRect().top;
    workspaceScrollViewport.style.maxHeight = `${Math.ceil(workspaceVisibleHeight)}px`;
}

// Recalculate the file list height when the table changes size.
const fileTableObserver = new ResizeObserver(sizeFileList);
// Find the table to observe for height changes.
const workspaceFileTable = document.querySelector('.file-table');
if (workspaceFileTable) fileTableObserver.observe(workspaceFileTable);
window.addEventListener('beforeunload', () => fileTableObserver.disconnect());

// Rabindra Neupane
// Synchronizes row checkboxes, the select-all checkbox, and selection counters.
function updateFileSelection() {
    const workspaceSummaryEl = document.getElementById('selected-files');
    if (workspaceSummaryEl) {
        // Display the new workspace summary text without interpreting it as markup.
        workspaceSummaryEl.textContent = selectedFileNames.size
            ? `${workspaceSelectionSource} (${selectedFileNames.size} selected): ${[...selectedFileNames].join(', ')}`
            : 'No files selected';
    }

    const workspaceRowChecks = Array.from(document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]'));
    for (const registeredUpdateCallback of workspaceRowChecks) {
        registeredUpdateCallback.checked = selectedFileNames.has(registeredUpdateCallback.value);
        // Find the file selection row that owns this control.
        const fileSelectionTr = registeredUpdateCallback.closest('tr');
        fileSelectionTr?.classList.toggle('selected-file', registeredUpdateCallback.checked);
        const workspaceNameCell = fileSelectionTr?.querySelector<HTMLElement>('.file-name-cell');
        if (workspaceNameCell) workspaceNameCell.draggable = registeredUpdateCallback.checked;
    }

    // Resolve the workspace count before updating its view.
    const workspaceCountEl = document.getElementById('selected-file-count');
    if (workspaceCountEl) {
        workspaceCountEl.textContent = `${selectedFileNames.size} file${selectedFileNames.size === 1 ? '' : 's'} selected`;
    }

    const workspaceMasterCheck = document.querySelector<HTMLInputElement>('#select-all-files');
    if (workspaceMasterCheck) {
        workspaceMasterCheck.checked = workspaceRowChecks.length > 0 && workspaceRowChecks.every(fileSelectionCb => fileSelectionCb.checked);
        workspaceMasterCheck.indeterminate = selectedFileNames.size > 0 && !workspaceMasterCheck.checked;
    }
    // Recalculate the available transfer actions from the current state.
    updateTransferActions();
}

// Rabindra Neupane
function formatFileSize(workspaceBytesValue: number): string {
    if (workspaceBytesValue < 1024) return `${workspaceBytesValue} B`;
    if (workspaceBytesValue < 1024 * 1024) return `${(workspaceBytesValue / 1024).toFixed(workspaceBytesValue < 10 * 1024 ? 1 : 0)} KB`;
    return `${(workspaceBytesValue / (1024 * 1024)).toFixed(1)} MB`;
}

function formatChunkSize(workspaceBytesValue?: number): string {
    if (!workspaceBytesValue || workspaceBytesValue <= 0) return '—';
    if (workspaceBytesValue < 1024) return `${workspaceBytesValue} B`;
    if (workspaceBytesValue < 1024 * 1024) return `${Math.round(workspaceBytesValue / 1024)} KiB`;
    return `${(workspaceBytesValue / (1024 * 1024)).toFixed(workspaceBytesValue % (1024 * 1024) === 0 ? 0 : 1)} MiB`;
}

// Rabindra Neupane
function formatModifiedTime(workspaceRawTs: string): string {
    const modifiedTimeDt = new Date(workspaceRawTs);
    return Number.isNaN(modifiedTimeDt.getTime()) ? workspaceRawTs : modifiedTimeDt.toLocaleString();
}

function matchesModifiedDate(workspaceRawTs: string): boolean {
    if (fileDateFilter === 'all') return true;
    // Interpret the modified date time as a date for display or comparison.
    const modifiedDateDt = new Date(workspaceRawTs);
    if (Number.isNaN(modifiedDateDt.getTime())) return false;

    if (fileDateFilter === 'custom') {
        const modifiedDateFrom = fileStartInput?.value ? new Date(`${fileStartInput.value}T00:00:00`) : null;
        const modifiedDateTo = fileEndInput?.value ? new Date(`${fileEndInput.value}T23:59:59.999`) : null;
        return (!modifiedDateFrom || modifiedDateDt >= modifiedDateFrom) && (!modifiedDateTo || modifiedDateDt <= modifiedDateTo);
    }

    const modifiedDateNow = new Date();
    const workspaceTodayMidnight = new Date(modifiedDateNow.getFullYear(), modifiedDateNow.getMonth(), modifiedDateNow.getDate());
    if (fileDateFilter === 'today') return modifiedDateDt >= workspaceTodayMidnight;

    const workspaceLookbackDays = fileDateFilter === 'week' ? 7 : 30;
    // Interpret the modified date cutoff as a date for display or comparison.
    const modifiedDateCutoff = new Date(workspaceTodayMidnight);
    modifiedDateCutoff.setDate(modifiedDateCutoff.getDate() - workspaceLookbackDays);
    return modifiedDateDt >= modifiedDateCutoff;
}

// fileCategory groups common extensions without asking the backend to infer a file's contents.
function classifyWorkspaceFile(workspaceFileName: string): string {
    // Normalize the extension so category matching ignores case.
    const workspaceFileExtension = workspaceFileName.includes('.') ? workspaceFileName.slice(workspaceFileName.lastIndexOf('.')).toLowerCase() : '';
    if (['.txt', '.doc', '.docx', '.rtf', '.odt', '.md'].includes(workspaceFileExtension)) return 'document';
    if (['.csv', '.xls', '.xlsx', '.ods'].includes(workspaceFileExtension)) return 'spreadsheet';
    if (workspaceFileExtension === '.pdf') return 'pdf';
    if (['.png', '.jpg', '.jpeg', '.gif', '.webp', '.bmp', '.svg'].includes(workspaceFileExtension)) return 'image';
    if (['.mp4', '.mov', '.avi', '.mkv', '.webm'].includes(workspaceFileExtension)) return 'video';
    return 'other';
}

// matchesFileSize applies the selected byte range using binary megabyte boundaries.
function matchesFileSize(workspaceSizeBytes: number): boolean {
    // Compare sizes in bytes using the selected binary size boundaries.
    const workspaceTenMegabytes = 10 * 1024 * 1024;
    // Set the upper boundary of the middle file-size range.
    const workspaceHundredMegabytes = 100 * 1024 * 1024;
    if (fileSizeFilter === 'small') return workspaceSizeBytes < workspaceTenMegabytes;
    if (fileSizeFilter === 'medium') return workspaceSizeBytes >= workspaceTenMegabytes && workspaceSizeBytes <= workspaceHundredMegabytes;
    if (fileSizeFilter === 'large') return workspaceSizeBytes > workspaceHundredMegabytes;
    return true;
}

// updateFileFilterSummary shows when one or more optional filters are narrowing the list.
function updateFilterSummary() {
    // Count only the filters that are currently narrowing the list.
    const workspaceActiveCount = [fileStatusFilter, fileTypeFilter, fileSizeFilter, fileDateFilter !== 'all' ? fileDateFilter : ''].filter(Boolean).length;
    if (fileFilterSummary) {
        fileFilterSummary.textContent = workspaceActiveCount ? `Filters (${workspaceActiveCount})` : 'Filters';
    }
    // Find the control that resets all active filters.
    const clearFiltersButton = document.getElementById('clear-filters-button') as HTMLButtonElement | null;
    if (clearFiltersButton) {
        clearFiltersButton.disabled = workspaceActiveCount === 0;
    }
}

// renderFileStatusFilter keeps all core FileSync statuses plus any backend-reported statuses available.
function renderStatusFilter(workspaceFileStatuses: Record<string, string>) {
    if (!fileFilterInput) return;
    // Keep the standard statuses available even when no files match them.
    const workspaceKnownStatuses = ['Local only', 'Modified', 'Synced', 'Conflict'];
    // Merge known statuses with statuses currently reported by Go.
    const workspaceAvailableStatuses = [...new Set([...workspaceKnownStatuses, ...Object.values(workspaceFileStatuses).filter(Boolean)])]
        .sort((workspaceFirstStatus, workspaceSecondStatus) => workspaceFirstStatus.localeCompare(workspaceSecondStatus));
    if (fileStatusFilter && !workspaceAvailableStatuses.includes(fileStatusFilter)) fileStatusFilter = '';
    // Replace the previous file filter input contents as a single update.
    fileFilterInput.replaceChildren(new Option('All statuses', ''));
    // Add each available status to the filter control.
    for (const currentPeerStatus of workspaceAvailableStatuses) fileFilterInput.appendChild(new Option(currentPeerStatus, currentPeerStatus));
    fileFilterInput.value = fileStatusFilter;
}

let fileActionsMenu: HTMLDivElement | null = null;
let fileActionsButton: HTMLButtonElement | null = null;

// closeFileActionsMenu removes the currently open per-file overflow menu.
function closeFileMenu() {
    // Remove the menu before clearing the active trigger.
    fileActionsMenu?.remove();
    if (fileActionsButton) fileActionsButton.setAttribute('aria-expanded', 'false');
    fileActionsMenu = null;
    fileActionsButton = null;
}

// selectSingleFile makes an overflow action operate on exactly the chosen table row.
function selectSingleFile(workspaceFileName: string) {
    // Replace the previous selection with the file that owns the action menu.
    selectedFileNames.clear();
    selectedFileNames.add(workspaceFileName);
    workspaceSelectionSource = 'File actions';
    // Recalculate selection totals and the actions that depend on them.
    updateFileSelection();
}

// pullSingleFile fetches the selected file from the one currently selected peer.
async function pullSingleFile(workspaceFileName: string) {
    // Require one specific peer so a pull has a single source.
    if (!selectedDeviceAddress || selectedDeviceID === '__all__') {
        if (recentFileActivity) recentFileActivity.textContent = 'Choose one online device before fetching a file.';
        return;
    }
    setTransferBusy(true);
    // Report failure through this view’s status text.
    try {
        // Fetch the file and read the resulting verification or conflict status.
        const workspacePullResult = await PullFileFromPeer(selectedDeviceAddress, workspaceFileName);
        if (recentFileActivity) {
            recentFileActivity.textContent = workspacePullResult.keepLocal
                ? `${workspaceFileName}: this device already has the newer version.`
                : workspacePullResult.conflictFile
                    ? `${workspaceFileName}: conflict preserved at ${workspacePullResult.conflictFile}.`
                    : `${workspaceFileName}: fetched ${workspacePullResult.chunksSent}/${workspacePullResult.totalChunks} chunks from the selected peer.`;
        }
        await refreshSyncedFiles();
    } catch (workspacePullError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not fetch ${workspaceFileName}: ${friendlyTransferError(workspacePullError)}`;
    } finally {
        setTransferBusy(false);
    }
}

// reconstructSingleFile rebuilds the cached file and verifies its chunk hashes.
async function reconstructSingleFile(workspaceFileName: string) {
    setTransferBusy(true);
    try {
        await ReconstructStoredFileContents(workspaceFileName);
        if (recentFileActivity) recentFileActivity.textContent = `${workspaceFileName}: reconstructed and SHA-256 verified in Reconstructed Files.`;
    } catch (workspaceReconstructionError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not verify ${workspaceFileName}: ${workspaceReconstructionError}`;
    // Show a verification failure in the activity panel.
    } finally {
        setTransferBusy(false);
    }
}

// archiveSingleFile keeps a protected archive copy before removing the workspace file.
async function archiveSingleFile(workspaceFileName: string) {
    const singleFileConfirmed = await showConfirmDialog({
        title: 'Archive File?',
        message: `Move ${workspaceFileName} to Archive? The file will leave Synced Files but remain restorable from Archive.`,
        confirmLabel: 'Archive File',
        variant: 'danger',
    });
    if (!singleFileConfirmed) return;
    try {
        await ArchiveSyncedFile(workspaceFileName);
        // Drop the archived file from the active selection before refreshing.
        selectedFileNames.delete(workspaceFileName);
        updateFileSelection();
        await refreshSyncedFiles();
        if (recentFileActivity) recentFileActivity.textContent = `${workspaceFileName}: archived and removed from Synced Files.`;
    } catch (workspaceArchiveError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not archive ${workspaceFileName}: ${workspaceArchiveError}`;
    }
}

// saveSingleFileToComputer copies one file through the native Save dialog without removing it from FileSync.
async function downloadWorkspaceFile(workspaceFileName: string) {
    try {
        // Ask the native Save dialog where to copy this file.
        const workspaceSavedPath = await SaveSyncedFileToComputer(workspaceFileName);
        // Distinguish a finished export from a canceled Save dialog.
        if (recentFileActivity) recentFileActivity.textContent = workspaceSavedPath
            ? `${workspaceFileName}: saved to ${workspaceSavedPath}.`
            : `${workspaceFileName}: save canceled.`;
    } catch (workspaceSaveError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not save ${workspaceFileName}: ${workspaceSaveError}`;
    }
}

// createFileActionButton builds one compact menu item with an optional unavailable hint.
function buildActionButton(visibleDisplayLabel: string, actionButtonDisabled: boolean, actionButtonHint: string, actionButtonAction: () => void) {
    // Use a native button for this file action.
    const workspaceMenuButton = document.createElement('button');
    workspaceMenuButton.type = 'button';
    workspaceMenuButton.className = 'file-actions-item';
    // Display the new workspace menu button text without interpreting it as markup.
    workspaceMenuButton.textContent = visibleDisplayLabel;
    workspaceMenuButton.disabled = actionButtonDisabled;
    workspaceMenuButton.title = actionButtonDisabled ? actionButtonHint : visibleDisplayLabel;
    // Handle click events from the workspace menu button.
    workspaceMenuButton.addEventListener('click', () => {
        if (workspaceMenuButton.disabled) return;
        closeFileMenu();
        actionButtonAction();
    });
    return workspaceMenuButton;
}

// Moves the folder and its contents to Archive after user confirmation.
async function deleteSingleFolder(workspaceFolderName: string) {
    const singleFolderConfirmed = await showConfirmDialog({
        title: 'Move Folder to Archive?',
        message: `Move "${workspaceFolderName}" and everything inside it to Archive? You can restore the folder from Archive.`,
        confirmLabel: 'Archive Folder',
        variant: 'danger',
    });
    if (!singleFolderConfirmed) return;
    // Report failure through this view’s status text.
    try {
        await DeleteSyncedFolder(workspaceFolderName);
        selectedFileNames.delete(workspaceFolderName);
        // Clear selected descendants because those files left the workspace too.
        for (const workspaceSelectedName of [...selectedFileNames]) {
            if (workspaceSelectedName.startsWith(`${workspaceFolderName}/`)) selectedFileNames.delete(workspaceSelectedName);
        }
        if (currentFolderPath === workspaceFolderName || currentFolderPath.startsWith(`${workspaceFolderName}/`)) {
            currentFolderPath = parentFolderOf(workspaceFolderName);
        }
        fileListSignature = '';
        await refreshSyncedFiles();
        if (recentFileActivity) recentFileActivity.textContent = `Moved folder ${workspaceFolderName} to Archive.`;
    } catch (workspaceDeleteError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not delete folder ${workspaceFolderName}: ${workspaceDeleteError}`;
    }
}

// renameSingleEntry prompts for a new name and renames the selected file or folder in place.
async function renameSingleEntry(workspaceFileName: string, workspaceIsFolder: boolean) {
    const workspaceCurrentName = baseNameOf(workspaceFileName);
    const workspaceDotIndex = !workspaceIsFolder ? workspaceCurrentName.lastIndexOf('.') : -1;
    const singleEntryExt = workspaceDotIndex > 0 ? workspaceCurrentName.slice(workspaceDotIndex) : '';
    const singleEntryStem = singleEntryExt ? workspaceCurrentName.slice(0, workspaceDotIndex) : workspaceCurrentName;
    const workspacePromptLabel = singleEntryExt
        ? `Rename file "${workspaceCurrentName}" (keeps ${singleEntryExt}) to:`
        : `Rename ${workspaceIsFolder ? 'folder' : 'file'} "${workspaceCurrentName}" to:`;
    const workspaceNextName = await showPromptDialog({
        title: workspaceIsFolder ? 'Rename Folder' : 'Rename File',
        message: workspacePromptLabel,
        defaultValue: singleEntryStem,
        confirmLabel: 'Rename',
    });
    if (workspaceNextName === null) return;
    let singleEntryTrimmed = workspaceNextName.trim();
    // Exit early when the single entry trimmed is unavailable.
    if (!singleEntryTrimmed) return;
    if (singleEntryExt && !singleEntryTrimmed.toLowerCase().endsWith(singleEntryExt.toLowerCase())) {
        singleEntryTrimmed = `${singleEntryTrimmed}${singleEntryExt}`;
    }
    if (singleEntryTrimmed === workspaceCurrentName) return;
    try {
        const workspaceRenamedPath = await RenameSyncedEntry(workspaceFileName, singleEntryTrimmed);
        if (selectedFileNames.has(workspaceFileName)) {
            selectedFileNames.delete(workspaceFileName);
            selectedFileNames.add(workspaceRenamedPath);
        }
        fileListSignature = '';
        // Reload the workspace listing from the file state on disk.
        await refreshSyncedFiles();
        if (recentFileActivity) recentFileActivity.textContent = `Renamed ${workspaceCurrentName} to ${baseNameOf(workspaceRenamedPath)}.`;
    } catch (workspaceRenameError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not rename ${workspaceCurrentName}: ${workspaceRenameError}`;
    }
}

// openFileActionsMenu displays single-file or folder actions without clipping inside the table.
function openFileMenu(workspaceActionButton: HTMLButtonElement | null, workspaceFileName: string, workspaceIsFolder = false, workspaceAnchorPoint?: { x: number; y: number }) {
    // Treat a second click on the same row menu button as a close action.
    if (!workspaceAnchorPoint && workspaceActionButton && fileActionsButton === workspaceActionButton) {
        closeFileMenu();
        return;
    }
    closeFileMenu();
    // Require one peer for actions that fetch a file.
    const hasSpecificPeer = Boolean(selectedDeviceAddress) && selectedDeviceID !== '__all__';
    // Offer Sync when the app is connected, idle, and has a destination.
    const workspaceCanSync = !transferInProgress && isRegistryReady && Boolean(selectedDeviceAddress);
    // Offer Fetch when exactly one destination can provide the file.
    const workspaceCanFetch = !transferInProgress && isRegistryReady && hasSpecificPeer;
    // Create the menu for this file or folder.
    const createElementMenu = document.createElement('div');
    createElementMenu.className = 'file-actions-menu';
    createElementMenu.setAttribute('role', 'menu');
    createElementMenu.setAttribute('aria-label', `Actions for ${workspaceFileName}`);
    if (workspaceIsFolder) {
        createElementMenu.append(
            buildActionButton('Open', false, '', () => {
                currentFolderPath = workspaceFileName;
                fileListSignature = '';
                void refreshSyncedFiles();
            }),
            buildActionButton('Sync now', !workspaceCanSync, 'Choose an online destination to sync this folder.', () => {
                selectSingleFile(workspaceFileName);
                void transferSelectedFiles(false);
            }),
            buildActionButton('Open Synced Files', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFilesFolder().catch(workspaceFolderError => {
                    if (recentFileActivity) recentFileActivity.textContent = `Could not open Synced Files: ${workspaceFolderError}`;
                });
            }),
            buildActionButton('Rename', !hasWailsGo() || transferInProgress, 'Wait for the current transfer to finish.', () => {
                void renameSingleEntry(workspaceFileName, true);
            }),
            buildActionButton('Download as ZIP', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void downloadWorkspaceFile(workspaceFileName);
            }),
            buildActionButton('Move to archive', transferInProgress, 'Wait for the current transfer to finish.', () => {
                void deleteSingleFolder(workspaceFileName);
            }),
        );
    } else {
        createElementMenu.append(
            buildActionButton('Open', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFile(workspaceFileName).catch(workspaceOpenError => {
                    if (recentFileActivity) recentFileActivity.textContent = `Could not open ${baseNameOf(workspaceFileName)}: ${workspaceOpenError}`;
                });
            }),
            buildActionButton('Sync now', !workspaceCanSync, 'Choose an online destination to sync this file.', () => {
                selectSingleFile(workspaceFileName);
                void transferSelectedFiles(false);
            }),
            buildActionButton('Fetch from peer', !workspaceCanFetch, 'Choose one specific online device to fetch this file.', () => {
                selectSingleFile(workspaceFileName);
                void pullSingleFile(workspaceFileName);
            }),
            buildActionButton('Rebuild & verify', transferInProgress, 'Wait for the current transfer to finish.', () => {
                selectSingleFile(workspaceFileName);
                void reconstructSingleFile(workspaceFileName);
            }),
            buildActionButton('Open Synced Files', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFilesFolder().catch(selectedFolderError => {
                    if (recentFileActivity) recentFileActivity.textContent = `Could not open Synced Files: ${selectedFolderError}`;
                });
            }),
            buildActionButton('Rename', !hasWailsGo() || transferInProgress, 'Wait for the current transfer to finish.', () => {
                void renameSingleEntry(workspaceFileName, false);
            }),
            buildActionButton('Save as…', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void downloadWorkspaceFile(workspaceFileName);
            }),
            buildActionButton('Move to archive', transferInProgress, 'Wait for the current transfer to finish.', () => {
                void archiveSingleFile(workspaceFileName);
            }),
        );
    }
    // Place the menu inside the body.
    document.body.appendChild(createElementMenu);
    // Measure the trigger so the menu can open beside it or at the pointer coordinates.
    const workspaceButtonBounds = workspaceActionButton?.getBoundingClientRect();
    // Measure the menu before positioning it within the viewport.
    const workspaceMenuBounds = createElementMenu.getBoundingClientRect();
    const workspaceRawLeft = workspaceAnchorPoint ? workspaceAnchorPoint.x : (workspaceButtonBounds ? workspaceButtonBounds.right - workspaceMenuBounds.width : 8);
    const workspaceRawTop = workspaceAnchorPoint ? workspaceAnchorPoint.y : (workspaceButtonBounds ? workspaceButtonBounds.bottom + 6 : 8);
    createElementMenu.style.left = `${Math.max(8, Math.min(workspaceRawLeft, window.innerWidth - workspaceMenuBounds.width - 8))}px`;
    createElementMenu.style.top = `${Math.max(8, Math.min(workspaceRawTop, window.innerHeight - workspaceMenuBounds.height - 8))}px`;
    workspaceActionButton?.setAttribute('aria-expanded', 'true');
    fileActionsMenu = createElementMenu;
    fileActionsButton = workspaceActionButton;
    createElementMenu.querySelector<HTMLButtonElement>('.file-actions-item:not(:disabled)')?.focus();
}

// Close the overflow menu when focus moves outside its button and surface.
document.addEventListener('pointerdown', workspacePointerEvent => {
    // Check whether the pointer pressed outside the open action menu.
    const selectedTransferTarget = workspacePointerEvent.target;
    if (selectedTransferTarget instanceof Node && !fileActionsMenu?.contains(selectedTransferTarget) && !fileActionsButton?.contains(selectedTransferTarget)) closeFileMenu();
});
document.addEventListener('keydown', workspaceKeyEvent => { if (workspaceKeyEvent.key === 'Escape') closeFileMenu(); });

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
        const [workspaceSyncedFiles, workspaceFileStatuses] = await Promise.all([
            ListSyncedFiles(),
            GetFileSyncStatuses().catch(() => ({} as Record<string, string>))
        ]);
        allSyncedEntries = workspaceSyncedFiles;
        if (currentFolderPath && !workspaceSyncedFiles.some(currentListEntry => currentListEntry.isDir && currentListEntry.name === currentFolderPath)) {
            currentFolderPath = '';
        }
        // Rebuild navigation links for the current workspace folder.
        renderFolderBreadcrumbs();

        // Drop selections whose files disappeared since the last refresh.
        for (const workspaceFileName of selectedFileNames) {
            if (!workspaceSyncedFiles.some(workspaceSyncedFile => workspaceSyncedFile.name === workspaceFileName)) selectedFileNames.delete(workspaceFileName);
        }
        updateFileSelection();
        // Keep the status choices current before filtering the visible file rows.
        renderStatusFilter(workspaceFileStatuses);

        // Check whether filters require looking beyond the current folder.
        const hasActiveFilter = Boolean(fileSearchTerm || fileStatusFilter || fileDateFilter !== 'all' || fileTypeFilter || fileSizeFilter);
        // Apply the current search and filters to the workspace entries.
        const filteredSyncedFiles = workspaceSyncedFiles.filter(selectedSyncedFile => {
            // Show the current folder by default and search across folders when filters are active.
            if (!hasActiveFilter && parentFolderOf(selectedSyncedFile.name) !== currentFolderPath) {
                return false;
            }
            // Use Local only when Go has no saved sync status for this file.
            const workspaceSyncStatus = workspaceFileStatuses[selectedSyncedFile.name] || 'Local only';
            // Identify folders separately from files categorized by extension.
            const workspaceEntryType = selectedSyncedFile.isDir ? 'folder' : classifyWorkspaceFile(selectedSyncedFile.name);
            return selectedSyncedFile.name.toLocaleLowerCase().includes(fileSearchTerm)
                && (!fileStatusFilter || workspaceSyncStatus === fileStatusFilter)
                && matchesModifiedDate(selectedSyncedFile.modified)
                && (!fileTypeFilter || workspaceEntryType === fileTypeFilter)
                && matchesFileSize(selectedSyncedFile.size);
        });
        // Compare the data and filter settings before rebuilding the table.
        const workspaceTableSignature = JSON.stringify({ syncedFiles: workspaceSyncedFiles, fileStatuses: workspaceFileStatuses, currentFolderPath, currentChunkSizeBytes: currentChunkBytes, fileSearchTerm, fileStatusFilter, fileDateFilter, fileTypeFilter, fileSizeFilter, customDateStart: fileStartInput?.value, customDateEnd: fileEndInput?.value });
        if (workspaceTableSignature !== fileListSignature) {
            // Find the table body that receives the filtered rows.
            const fileTableBody = document.getElementById('synced-file-list');
            if (!fileTableBody) return;
            closeFileMenu();
            // Replace the previous file table body contents as a single update.
            fileTableBody.replaceChildren();
            // Build the table rows from the filtered entries.
            for (const deviceSyncedFile of filteredSyncedFiles) {
                // Use the entry type to choose the folder or file row behavior.
                const workspaceIsFolder = Boolean(deviceSyncedFile.isDir);
                // Create one table row for this workspace entry.
                const workspaceFileRow = document.createElement('tr');
                workspaceFileRow.dataset.entryName = deviceSyncedFile.name;
                if (workspaceIsFolder) {
                    // Apply the is folder row style for this state.
                    workspaceFileRow.classList.add('is-folder-row');
                    workspaceFileRow.dataset.folderPath = deviceSyncedFile.name;
                }

                if (workspaceIsFolder) {
                    // Handle dragover events from the workspace file row.
                    workspaceFileRow.addEventListener('dragover', workspaceDragEvent => {
                        // Allow dragging over a folder only when it is a valid destination.
                        if (!canAcceptDrop(draggedEntryPaths, deviceSyncedFile.name)) return;
                        workspaceDragEvent.preventDefault();
                        workspaceFileRow.classList.add('is-drop-target');
                    });
                    // Handle dragleave events from the workspace file row.
                    workspaceFileRow.addEventListener('dragleave', () => {
                        workspaceFileRow.classList.remove('is-drop-target');
                    });
                    workspaceFileRow.addEventListener('drop', selectedDragEvent => {
                        // Handle this interaction in the workspace before the browser applies its default action.
                        selectedDragEvent.preventDefault();
                        workspaceFileRow.classList.remove('is-drop-target');
                        // Recover the dragged path from the browser when needed.
                        const workspaceFallbackPath = selectedDragEvent.dataTransfer?.getData('text/plain') || '';
                        // Use every dragged selection when moving into this folder.
                        const pathsToMove = draggedEntryPaths.length > 0 ? [...draggedEntryPaths] : (workspaceFallbackPath ? [workspaceFallbackPath] : []);
                        draggedEntryPaths = [];
                        if (pathsToMove.length > 0) void moveSelectedEntries(pathsToMove, deviceSyncedFile.name);
                    });
                }

                // Reserve the first cell for the selection control.
                const workspaceCheckboxCell = document.createElement('td');
                // Reserve the file name cell for the label and drag handle.
                const workspaceNameCell = document.createElement('td');
                workspaceNameCell.draggable = selectedFileNames.has(deviceSyncedFile.name);
                workspaceNameCell.className = 'file-name-cell';
                // Handle dragstart events from the workspace name cell.
                workspaceNameCell.addEventListener('dragstart', deviceDragEvent => {
                    finishDragSelection();
                    draggedEntryPaths = selectedFileNames.has(deviceSyncedFile.name) && selectedFileNames.size > 1
                        ? [...selectedFileNames]
                        : [deviceSyncedFile.name];
                    deviceDragEvent.dataTransfer?.setData('text/plain', deviceSyncedFile.name);
                    if (deviceDragEvent.dataTransfer) deviceDragEvent.dataTransfer.effectAllowed = 'move';
                    document.querySelectorAll<HTMLTableRowElement>('#synced-file-list tr').forEach(currentDataRow => {
                        // Find the row checkbox to display whether the drag selected it.
                        const querySelectorCheckbox = currentDataRow.querySelector<HTMLInputElement>('input[type="checkbox"]');
                        if (querySelectorCheckbox && draggedEntryPaths.includes(querySelectorCheckbox.value)) {
                            currentDataRow.classList.add('is-dragging');
                        }
                    });
                });
                // Handle dragend events from the workspace name cell.
                workspaceNameCell.addEventListener('dragend', () => {
                    draggedEntryPaths = [];
                    document.querySelectorAll('#synced-file-list tr.is-dragging').forEach(syncedFilesRow => {
                        // Clear the is dragging style when the state ends.
                        syncedFilesRow.classList.remove('is-dragging');
                    });
                });

                // Create the native input that selects this workspace entry.
                const workspaceFileCheckbox = document.createElement('input');
                workspaceFileCheckbox.type = 'checkbox';
                workspaceFileCheckbox.name = 'sync-file';
                workspaceFileCheckbox.value = deviceSyncedFile.name;
                workspaceFileCheckbox.checked = selectedFileNames.has(deviceSyncedFile.name);
                // Reflect the selected file state in the control’s styling.
                workspaceFileRow.classList.toggle('selected-file', workspaceFileCheckbox.checked);
                // Keep the row checkbox and shared selection in sync.
                const workspaceToggleSelection = (workspaceIsChecked: boolean) => {
                    if (workspaceIsChecked) selectedFileNames.add(deviceSyncedFile.name);
                    else selectedFileNames.delete(deviceSyncedFile.name);
                    workspaceSelectionSource = 'Synced Files';
                    // Recalculate selection totals and the actions that depend on them.
                    updateFileSelection();
                };
                workspaceFileRow.addEventListener('mousedown', workspaceMouseEvent => {
                    if (workspaceMouseEvent.button !== 0) return;
                    // Read where the drag started so row actions can handle their own clicks.
                    const selectedTransferTarget = workspaceMouseEvent.target as HTMLElement | null;
                    if (selectedTransferTarget === workspaceFileCheckbox || selectedTransferTarget?.closest('.file-actions-trigger')) {
                        return;
                    }
                    if (selectedTransferTarget?.closest('.file-name-cell') && selectedFileNames.has(deviceSyncedFile.name)) {
                        return;
                    }
                    // Handle this interaction in the workspace before the browser applies its default action.
                    workspaceMouseEvent.preventDefault();
                    suppressRowClick = false;
                    leftDragSelecting = true;
                    leftTargetChecked = !selectedFileNames.has(deviceSyncedFile.name);
                    leftAnchorName = deviceSyncedFile.name;
                    leftDragActivated = false;
                    // Apply the is left selecting style for this state.
                    document.getElementById('synced-file-list')?.classList.add('is-left-selecting');
                });
                workspaceFileCheckbox.addEventListener('change', () => {
                    workspaceToggleSelection(workspaceFileCheckbox.checked);
                });
                // Handle click events from the workspace checkbox cell.
                workspaceCheckboxCell.addEventListener('click', workspaceClickEvent => {
                    if (workspaceClickEvent.target === workspaceFileCheckbox) return;
                    if (suppressRowClick) {
                        suppressRowClick = false;
                        return;
                    }
                    workspaceToggleSelection(!selectedFileNames.has(deviceSyncedFile.name));
                });

                // Show full paths in filtered results to distinguish similar names.
                const workspaceDisplayLabel = hasActiveFilter ? deviceSyncedFile.name : baseNameOf(deviceSyncedFile.name);
                if (workspaceIsFolder) {
                    // Let the user open this folder from its name.
                    const workspaceFolderButton = document.createElement('button');
                    workspaceFolderButton.type = 'button';
                    workspaceFolderButton.className = 'folder-name-button';
                    workspaceFolderButton.title = 'Click to select, double-click to open';
                    workspaceFolderButton.append(
                        createLucideIcon(Folder, { size: 15 }),
                        document.createTextNode(workspaceDisplayLabel),
                    );
                    // Handle click events from the workspace folder button.
                    workspaceFolderButton.addEventListener('click', () => {
                        if (suppressRowClick) {
                            suppressRowClick = false;
                            return;
                        }
                        workspaceToggleSelection(!selectedFileNames.has(deviceSyncedFile.name));
                    });
                    // Handle dblclick events from the workspace file row.
                    workspaceFileRow.addEventListener('dblclick', dblClickEvent => {
                        if (dblClickEvent.target === workspaceFileCheckbox) return;
                        currentFolderPath = deviceSyncedFile.name;
                        fileListSignature = '';
                        // Reload the workspace listing from the file state on disk.
                        void refreshSyncedFiles();
                    });
                    workspaceNameCell.appendChild(workspaceFolderButton);
                } else {
                    // Display the new workspace name cell text without interpreting it as markup.
                    workspaceNameCell.textContent = workspaceDisplayLabel;
                    workspaceNameCell.title = 'Click to select, double-click to open';
                    workspaceNameCell.addEventListener('click', () => {
                        if (suppressRowClick) {
                            suppressRowClick = false;
                            return;
                        }
                        workspaceToggleSelection(!selectedFileNames.has(deviceSyncedFile.name));
                    });
                    // Handle dblclick events from the workspace name cell.
                    workspaceNameCell.addEventListener('dblclick', () => {
                        void OpenSyncedFile(deviceSyncedFile.name).catch(workspaceOpenError => {
                            if (recentFileActivity) recentFileActivity.textContent = `Could not open ${deviceSyncedFile.name}: ${workspaceOpenError}`;
                        });
                    });
                }

                workspaceCheckboxCell.appendChild(workspaceFileCheckbox);
                workspaceFileRow.appendChild(workspaceCheckboxCell);
                workspaceFileRow.appendChild(workspaceNameCell);

                // Use Local only as the row's default status.
                const selectedSyncStatus = workspaceFileStatuses[deviceSyncedFile.name] || 'Local only';
                // Format the file's byte count for the table.
                const workspaceSizeText = formatFileSize(deviceSyncedFile.size);
                const chunkSizeText = workspaceIsFolder ? '—' : formatChunkSize(deviceSyncedFile.lastSyncChunkSize);
                // Show the file's status, size, modified time, and last sync chunk size in separate cells.
                for (const [workspaceColumnIndex, workspaceCellText] of [selectedSyncStatus, workspaceSizeText, formatModifiedTime(deviceSyncedFile.modified), chunkSizeText].entries()) {
                    // Create a cell for this column value.
                    const workspaceTableCell = document.createElement('td');
                    if (workspaceColumnIndex === 0) {
                        // Render sync status as a badge separate from ordinary text.
                        const workspaceStatusBadge = document.createElement('span');
                        workspaceStatusBadge.className = `status-pill file-status-${selectedSyncStatus.toLowerCase().replace(/\s+/g, '-')}`;
                        workspaceStatusBadge.textContent = workspaceCellText;
                        workspaceTableCell.appendChild(workspaceStatusBadge);
                    } else {
                        // Display the new workspace table cell text without interpreting it as markup.
                        workspaceTableCell.textContent = workspaceCellText;
                    }
                    workspaceFileRow.appendChild(workspaceTableCell);
                }
                workspaceFileRow.addEventListener('contextmenu', workspaceContextEvent => {
                    // Handle this interaction in the workspace before the browser applies its default action.
                    workspaceContextEvent.preventDefault();
                    workspaceContextEvent.stopPropagation();
                    if (!selectedFileNames.has(deviceSyncedFile.name)) {
                        selectSingleFile(deviceSyncedFile.name);
                    }
                    openFileMenu(null, deviceSyncedFile.name, workspaceIsFolder, {
                        x: workspaceContextEvent.clientX,
                        y: workspaceContextEvent.clientY,
                    });
                });
                // Place the workspace file row inside the file table body.
                fileTableBody.appendChild(workspaceFileRow);
            }
            // Explain an empty filtered result without treating the workspace itself as empty.
            if (filteredSyncedFiles.length === 0 && (workspaceSyncedFiles.length > 0 || currentFolderPath !== '')) {
                // Add a result row when the current filters hide every entry.
                const noMatchesRow = document.createElement('tr');
                // Create the cell that explains that no files matched.
                const noMatchesCell = document.createElement('td');
                noMatchesCell.colSpan = 7;
                noMatchesCell.className = 'file-filter-empty';
                // Display the new no matches cell text without interpreting it as markup.
                noMatchesCell.textContent = hasActiveFilter
                    ? 'No files match the current search and filter.'
                    : 'This folder is empty. Drag files here or add files/folders.';
                // Place the no matches cell inside the no matches row.
                noMatchesRow.appendChild(noMatchesCell);
                fileTableBody.appendChild(noMatchesRow);
            }
            sizeFileList();
            fileListSignature = workspaceTableSignature;
        }
        // Find the viewport to hide when showing the empty workspace.
        const workspaceTableScroll = document.getElementById('file-table-scroll');
        // Find the message shown when the workspace contains no files.
        const workspaceEmptyState = document.getElementById('file-empty-state');
        // Show the empty workspace only at the root when there are no entries.
        const showEmptyState = workspaceSyncedFiles.length === 0 && currentFolderPath === '';
        if (workspaceTableScroll) workspaceTableScroll.hidden = showEmptyState;
        if (workspaceEmptyState) workspaceEmptyState.hidden = !showEmptyState;
        if (fileListStatus) {
            // Display the new file list status text without interpreting it as markup.
            fileListStatus.textContent = hasActiveFilter && workspaceSyncedFiles.length
                ? `${filteredSyncedFiles.length} of ${workspaceSyncedFiles.length} item(s) shown`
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
    // Reload the workspace listing from the file state on disk.
    void refreshSyncedFiles();
});

// Apply a selected status filter without changing the currently selected files.
fileFilterInput?.addEventListener('change', () => {
    fileStatusFilter = fileFilterInput.value;
    updateFilterSummary();
    updateFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Apply a local-time modified-date range without changing the selected files.
fileDateInput?.addEventListener('change', () => {
    fileDateFilter = fileDateInput.value;
    if (customDateRange) customDateRange.hidden = fileDateFilter !== 'custom';
    updateFilterSummary();
    updateFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Apply extension-based categories without examining or modifying file contents.
fileTypeInput?.addEventListener('change', () => {
    fileTypeFilter = fileTypeInput.value;
    updateFilterSummary();
    updateFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Apply the selected byte range to the visible file list.
fileSizeInput?.addEventListener('change', () => {
    fileSizeFilter = fileSizeInput.value;
    updateFilterSummary();
    updateFilterDropdowns();
    fileListSignature = '';
    void refreshSyncedFiles();
});

// Refilter after either custom-range boundary changes.
for (const workspaceDateInput of [fileStartInput, fileEndInput]) {
    workspaceDateInput?.addEventListener('change', () => {
        fileListSignature = '';
        void refreshSyncedFiles();
    });
}

// Keep the redraw callbacks for the custom filter controls.
const filterSyncCallbacks: (() => void)[] = [];

// Refresh all custom filters after their native values change.
function updateFilterDropdowns() {
    // Run each filter's redraw callback.
    for (const workspaceSyncCallback of filterSyncCallbacks) workspaceSyncCallback();
}

// Close every filter dropdown except the one being opened.
function closeFilterDropdowns(workspaceExceptWrapper?: HTMLElement) {
    // Keep the requested dropdown open while dismissing the others.
    document.querySelectorAll<HTMLElement>('.filter-dropdown.is-open').forEach(filterDropdownsDropdown => {
        if (filterDropdownsDropdown !== workspaceExceptWrapper) filterDropdownsDropdown.classList.remove('is-open');
    });
}

// Replaces native OS select popups with compact dark dropdowns capped at 3 visible options with scroll.
function setupFilterDropdown(selectedSelectElement: HTMLSelectElement | null) {
    if (!selectedSelectElement || !selectedSelectElement.parentElement) return;
    // Create a wrapper for the filter trigger and options.
    const createElementWrapper = document.createElement('div');
    createElementWrapper.className = 'filter-dropdown';

    // Use a native button to open the custom filter list.
    const createElementTrigger = document.createElement('button');
    createElementTrigger.type = 'button';
    createElementTrigger.className = 'filter-dropdown-trigger';
    // Set the aria haspopup attribute needed by the trigger.
    createElementTrigger.setAttribute('aria-haspopup', 'listbox');
    createElementTrigger.setAttribute('aria-expanded', 'false');

    // Create the label that mirrors the selected option.
    const workspaceTriggerLabel = document.createElement('span');
    workspaceTriggerLabel.className = 'filter-dropdown-label';
    // Add the dropdown arrow to the trigger.
    const workspaceTriggerChevron = createLucideIcon(ChevronDown, { size: 14 });
    createElementTrigger.append(workspaceTriggerLabel, workspaceTriggerChevron);

    // Create the list of choices shown by the custom filter.
    const createElementMenu = document.createElement('div');
    createElementMenu.className = 'filter-dropdown-menu';
    createElementMenu.setAttribute('role', 'listbox');

    // Rebuild the custom choices when the native select changes.
    const workspaceRenderOptions = () => {
        // Read the selected label or fall back to the first choice.
        const workspaceSelectedOption = selectedSelectElement.selectedOptions[0] ?? selectedSelectElement.options[0];
        workspaceTriggerLabel.textContent = workspaceSelectedOption?.textContent ?? '';
        createElementMenu.replaceChildren();
        // Build the visible choices from the native select options.
        for (const currentSelectionOption of Array.from(selectedSelectElement.options)) {
            // Create an actionable row for each available filter option.
            const workspaceOptionButton = document.createElement('button');
            workspaceOptionButton.type = 'button';
            workspaceOptionButton.className = 'filter-dropdown-option';
            // Expose the workspace option button as part of the keyboard navigation pattern.
            workspaceOptionButton.setAttribute('role', 'option');
            // Highlight the option that matches the current native value.
            const workspaceIsSelected = currentSelectionOption.value === selectedSelectElement.value;
            workspaceOptionButton.classList.toggle('is-selected', workspaceIsSelected);
            workspaceOptionButton.setAttribute('aria-selected', String(workspaceIsSelected));
            // Display the new workspace option button text without interpreting it as markup.
            workspaceOptionButton.textContent = currentSelectionOption.textContent ?? '';
            workspaceOptionButton.addEventListener('click', workspaceClickEvent => {
                workspaceClickEvent.preventDefault();
                // Keep the parent control from handling the same interaction.
                workspaceClickEvent.stopPropagation();
                selectedSelectElement.value = currentSelectionOption.value;
                createElementWrapper.classList.remove('is-open');
                // Set the aria expanded attribute needed by the trigger.
                createElementTrigger.setAttribute('aria-expanded', 'false');
                selectedSelectElement.dispatchEvent(new Event('change', { bubbles: true }));
                workspaceRenderOptions();
            });
            // Place the workspace option button inside the menu.
            createElementMenu.appendChild(workspaceOptionButton);
        }
    };

    createElementTrigger.addEventListener('click', selectedClickEvent => {
        selectedClickEvent.preventDefault();
        // Keep the parent control from handling the same interaction.
        selectedClickEvent.stopPropagation();
        // Decide whether this click should open or close the list.
        const workspaceWillOpen = !createElementWrapper.classList.contains('is-open');
        closeFilterDropdowns(createElementWrapper);
        createElementWrapper.classList.toggle('is-open', workspaceWillOpen);
        // Set the aria expanded attribute needed by the trigger.
        createElementTrigger.setAttribute('aria-expanded', String(workspaceWillOpen));
        if (workspaceWillOpen) {
            workspaceRenderOptions();
        }
    });

    // Apply the filter native select style for this state.
    selectedSelectElement.classList.add('filter-native-select');
    selectedSelectElement.tabIndex = -1;
    selectedSelectElement.setAttribute('aria-hidden', 'true');
    selectedSelectElement.parentElement.insertBefore(createElementWrapper, selectedSelectElement);
    // Place the trigger inside the wrapper.
    createElementWrapper.append(createElementTrigger, createElementMenu, selectedSelectElement);

    // Redraw the custom choices when the available statuses change.
    const workspaceOptionObserver = new MutationObserver(workspaceRenderOptions);
    workspaceOptionObserver.observe(selectedSelectElement, { childList: true });
    selectedSelectElement.addEventListener('change', workspaceRenderOptions);
    filterSyncCallbacks.push(workspaceRenderOptions);
    workspaceRenderOptions();
}

// Attach the custom dropdown to each available filter.
for (const workspaceSelectElement of [fileFilterInput, fileTypeInput, fileDateInput, fileSizeInput]) {
    setupFilterDropdown(workspaceSelectElement);
}

document.addEventListener('pointerdown', workspacePointerEvent => {
    // Check whether the pointer pressed outside the filter dropdowns.
    const selectedTransferTarget = workspacePointerEvent.target as Node | null;
    if (!selectedTransferTarget || !(selectedTransferTarget as Element).closest?.('.filter-dropdown')) {
        closeFilterDropdowns();
    }
});

document.getElementById('clear-filters-button')?.addEventListener('click', () => {
    if (fileFilterInput) fileFilterInput.value = '';
    fileStatusFilter = '';
    if (fileTypeInput) fileTypeInput.value = '';
    fileTypeFilter = '';
    if (fileDateInput) fileDateInput.value = 'all';
    fileDateFilter = 'all';
    if (fileStartInput) fileStartInput.value = '';
    if (fileEndInput) fileEndInput.value = '';
    if (customDateRange) customDateRange.hidden = true;
    if (fileSizeInput) fileSizeInput.value = '';
    fileSizeFilter = '';
    updateFilterDropdowns();
    updateFilterSummary();
    updateFilterDropdowns();
    fileListSignature = '';
    // Reload the workspace listing from the file state on disk.
    void refreshSyncedFiles();
});

// Collapse the file filter popover when clicking outside or pressing Escape.
document.addEventListener('pointerdown', (workspacePointerEvent) => {
    if (!fileFilterMenu?.open) return;
    if (!(workspacePointerEvent.target instanceof Node) || !fileFilterMenu.contains(workspacePointerEvent.target)) {
        fileFilterMenu.open = false;
        fileFilterMenu.removeAttribute('open');
    }
});

// Handle keydown events from the document.
document.addEventListener('keydown', (workspaceKeyEvent) => {
    if (workspaceKeyEvent.key === 'Escape' && fileFilterMenu?.open) {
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
    // Update whether the refresh files button can accept input.
    refreshFilesButton.disabled = true;
    refreshFilesButton.classList.add('is-refreshing');
    refreshFilesButton.setAttribute('aria-busy', 'true');
    if (refreshFilesLabel) refreshFilesLabel.textContent = 'Refreshing…';
    // Apply the is refreshing style for this state.
    fileDetailsPanel?.classList.add('is-refreshing');
    if (fileRefreshOverlay) fileRefreshOverlay.hidden = false;
    if (fileListStatus) fileListStatus.textContent = 'Refreshing Synced Files folder…';
    // Clear the active filter so refresh restores the complete workspace list.
    if (fileSearchInput) fileSearchInput.value = '';
    fileSearchTerm = '';
    if (fileFilterInput) fileFilterInput.value = '';
    fileStatusFilter = '';
    if (fileDateInput) fileDateInput.value = 'all';
    fileDateFilter = 'all';
    if (fileTypeInput) fileTypeInput.value = '';
    fileTypeFilter = '';
    if (fileSizeInput) fileSizeInput.value = '';
    fileSizeFilter = '';
    if (fileStartInput) fileStartInput.value = '';
    if (fileEndInput) fileEndInput.value = '';
    if (customDateRange) customDateRange.hidden = true;
    updateFilterSummary();
    updateFilterDropdowns();
    selectedFileNames.clear();
    // Recalculate selection totals and the actions that depend on them.
    updateFileSelection();
    fileListSignature = '';
    try {
        // Yield twice so Windows WebView paints the folder-wide progress state before the Go call returns.
        await new Promise<void>(workspaceResolveValue => requestAnimationFrame(() => requestAnimationFrame(() => workspaceResolveValue())));
        await refreshSyncedFiles();
        // Keep fast local scans visible long enough for a person to recognize the completed refresh.
        const remainingFeedbackTime = 400 - (performance.now() - refreshStartedAt);
        if (remainingFeedbackTime > 0) await new Promise(selectedResolveValue => window.setTimeout(selectedResolveValue, remainingFeedbackTime));
    } finally {
        // Update whether the refresh files button can accept input.
        refreshFilesButton.disabled = false;
        refreshFilesButton.classList.remove('is-refreshing');
        refreshFilesButton.removeAttribute('aria-busy');
        if (refreshFilesLabel) refreshFilesLabel.textContent = 'Refresh';
        // Clear the is refreshing style when the state ends.
        fileDetailsPanel?.classList.remove('is-refreshing');
        if (fileRefreshOverlay) fileRefreshOverlay.hidden = true;
    }
});

// Rabindra Neupane
// Opens the native file picker through Go and adds chosen files to Synced Files.
async function addWorkspaceFiles(workspaceClickedButton = selectFileButton) {
    if (!workspaceClickedButton) return;
    // Find the caption without disturbing the import button's icon.
    const buttonLabelSpan = workspaceClickedButton.querySelector('span:last-child');
    // Remember the caption so it can be restored after import.
    const originalButtonLabel = buttonLabelSpan?.textContent ?? 'Add Files';
    // Keep the picker button busy until the import and refresh finish.
    workspaceClickedButton.disabled = true;
    if (buttonLabelSpan) buttonLabelSpan.textContent = 'Adding...';
    try {
        // Ask the native picker for files and read the import result.
        const workspaceAddResult = await ImportSelectedWorkspaceFiles();
        await refreshSyncedFiles();
        if (workspaceAddResult.names.length) {
            selectedFileNames.clear();
            workspaceAddResult.names.forEach(workspaceFileName => selectedFileNames.add(workspaceFileName));
            workspaceSelectionSource = 'File picker — Synced Files';
            // Recalculate selection totals and the actions that depend on them.
            updateFileSelection();
        }
        if (workspaceAddResult.errors.length && recentFileActivity) recentFileActivity.textContent = workspaceAddResult.errors.join('\n');
    } catch (fileAddError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot add file: ${fileAddError}`;
    } finally {
        workspaceClickedButton.disabled = false;
        if (buttonLabelSpan) buttonLabelSpan.textContent = originalButtonLabel;
    }
}

async function importDroppedFiles(workspaceFilePaths: string[], workspaceTargetFolder = currentFolderPath) {
    if (workspaceFilePaths.length === 0) return;
    // Report failure through this view’s status text.
    try {
        const droppedFilesOutcome = await AddDroppedFilesToFolder(workspaceFilePaths, workspaceTargetFolder);
        await refreshSyncedFiles();
        if (droppedFilesOutcome.names.length) {
            selectedFileNames.clear();
            // Process each entry in the names.
            for (const currentDisplayName of droppedFilesOutcome.names) {
                selectedFileNames.add(currentDisplayName);
            }
            workspaceSelectionSource = 'Dropped items — Synced Files';
            // Recalculate selection totals and the actions that depend on them.
            updateFileSelection();
            if (recentFileActivity) {
                const droppedFilesSuffix = droppedFilesOutcome.names.length === 1 ? '' : 's';
                recentFileActivity.textContent = `${droppedFilesOutcome.names.length} item${droppedFilesSuffix} added to ${workspaceTargetFolder || 'Synced Files'}.`;
            }
        }
        if (droppedFilesOutcome.errors.length && recentFileActivity) {
            recentFileActivity.textContent = droppedFilesOutcome.errors.join('\n');
        }
    } catch (currentOperationError) {
        if (recentFileActivity) {
            recentFileActivity.textContent = `Cannot add dropped item: ${friendlyTransferError(currentOperationError)}`;
        }
    }
}

document.getElementById('new-folder-button')?.addEventListener('click', async () => {
    // Ask the user to name the new folder.
    const workspaceFolderName = await showPromptDialog({
        title: 'New Folder',
        message: 'Enter a name for the new folder:',
        placeholder: 'Folder name',
        confirmLabel: 'Create Folder',
    });
    if (!workspaceFolderName || !workspaceFolderName.trim()) return;
    // Trim the name and remove path separators.
    const workspaceCleanName = workspaceFolderName.trim().replace(/[\\/]+/g, '');
    // Place the folder under the current workspace path.
    const workspaceRelativePath = currentFolderPath ? `${currentFolderPath}/${workspaceCleanName}` : workspaceCleanName;
    try {
        await CreateSyncFolder(workspaceRelativePath);
        fileListSignature = '';
        // Reload the workspace listing from the file state on disk.
        await refreshSyncedFiles();
        if (recentFileActivity) recentFileActivity.textContent = `Created folder ${workspaceRelativePath}.`;
    } catch (workspaceFolderError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot create folder: ${workspaceFolderError}`;
    }
});

document.getElementById('add-folder-button')?.addEventListener('click', async () => {
    // Find the control that imports an existing folder.
    const addFolderBtn = document.getElementById('add-folder-button') as HTMLButtonElement | null;
    // Find the caption shown while a folder is being added.
    const workspaceLabelSpan = addFolderBtn?.querySelector('span:last-child');
    // Save the normal caption for when the import completes.
    const workspaceOriginalLabel = workspaceLabelSpan?.textContent ?? 'Add Folder';
    if (addFolderBtn) addFolderBtn.disabled = true;
    if (workspaceLabelSpan) workspaceLabelSpan.textContent = 'Adding...';
    // Report failure through this view’s status text.
    try {
        // Ask the native picker for a folder and read the import result.
        const workspaceAddResult = await ImportSelectedWorkspaceFolder();
        fileListSignature = '';
        await refreshSyncedFiles();
        if (workspaceAddResult.names.length) {
            selectedFileNames.clear();
            workspaceAddResult.names.forEach(currentDisplayName => selectedFileNames.add(currentDisplayName));
            workspaceSelectionSource = 'Folder picker — Synced Files';
            // Recalculate selection totals and the actions that depend on them.
            updateFileSelection();
            if (recentFileActivity) recentFileActivity.textContent = `Added folder ${workspaceAddResult.names.join(', ')} to Synced Files.`;
        }
        if (workspaceAddResult.errors.length && recentFileActivity) recentFileActivity.textContent = workspaceAddResult.errors.join('\n');
    } catch (folderAddError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot add folder: ${folderAddError}`;
    } finally {
        if (addFolderBtn) addFolderBtn.disabled = false;
        if (workspaceLabelSpan) workspaceLabelSpan.textContent = workspaceOriginalLabel;
    }
});
// Handle click events from the select file button.
selectFileButton?.addEventListener('click', () => { void addWorkspaceFiles(); });
document.getElementById('empty-add-files')?.addEventListener('click', workspaceClickEvent => {
    void addWorkspaceFiles(workspaceClickEvent.currentTarget as HTMLButtonElement);
});
document.getElementById('select-all-files')?.addEventListener('change', workspaceChangeEvent => {
    // Read whether the select-all control was checked or cleared.
    const workspaceAllChecked = (workspaceChangeEvent.currentTarget as HTMLInputElement).checked;
    document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]').forEach(workspaceCheckboxInput => {
        if (workspaceAllChecked) selectedFileNames.add(workspaceCheckboxInput.value);
        else selectedFileNames.delete(workspaceCheckboxInput.value);
    });
    workspaceSelectionSource = 'Synced Files';
    // Recalculate selection totals and the actions that depend on them.
    updateFileSelection();
});

// Rabindra Neupane
void refreshSyncedFiles();
updateTransferActions();
// Poll for workspace changes that are not handled by an event.
const fileListTimer = window.setInterval(() => { void refreshSyncedFiles(); }, 2000);
window.addEventListener('beforeunload', () => window.clearInterval(fileListTimer));

///// Nisham Karki
let workspaceRecentActivites: string[] = [];
// Keep the compact activity feed limited to five updates.
const maxActivityUpdates = 5;

// Adds one message to the compact sidebar feed and keeps only the five newest updates.
function addRecentActivity(currentStatusMessage: string) {
    // Ignore empty messages so the compact feed always contains meaningful status updates.
    const workspaceTrimmedMessage = currentStatusMessage.trim();
    if (!workspaceTrimmedMessage) return;
    // Put the newest update first and discard the oldest update after the fixed limit.
    workspaceRecentActivites.unshift(workspaceTrimmedMessage);
    workspaceRecentActivites = workspaceRecentActivites.slice(0, maxActivityUpdates);
    // Refresh the visible sidebar list unless a transfer is actively writing its own progress.
    if (recentFileActivity && !transferInProgress) recentFileActivity.textContent = workspaceRecentActivites.join('\n');
}

interface BackendSystemLogEvent {
    level: SystemLogLevel;
    source: string;
    message: string;
}

// Mirror status updates and technical errors from the sidebar feed into the shared Settings log store.
if (recentFileActivity) {
    // Mirror the latest activity message into the session history.
    const workspaceActivityObserver = new MutationObserver(() => {
        // Read and trim the sidebar activity after its message changes.
        const currentDisplayText = recentFileActivity.textContent?.trim() ?? '';
        if (!currentDisplayText || currentDisplayText === 'No recent activity') return;
        // Inspect the first line to decide how to classify the message.
        const workspaceFirstLine = currentDisplayText.split('\n')[0] ?? currentDisplayText;
        appendActivityFeedEntry('Workspace', workspaceFirstLine);
        if (/^(failed|cannot|could not|error)/i.test(workspaceFirstLine)) {
            // Record the outcome in the session log for later diagnosis.
            appendSystemLog('error', workspaceFirstLine);
        } else if (/offline|conflict|unavailable|not confirmed/i.test(workspaceFirstLine)) {
            appendSystemLog('warn', workspaceFirstLine);
        }
    });
    workspaceActivityObserver.observe(recentFileActivity, { childList: true, characterData: true, subtree: true });
}

if (transferErrorText) {
    // Watch the transfer details for new diagnostic messages.
    const workspaceErrorObserver = new MutationObserver(() => {
        // Read the latest technical details before splitting them into log entries.
        const currentDisplayText = transferErrorText.textContent?.trim() ?? '';
        if (!currentDisplayText) return;
        // Record each nonempty diagnostic line as a separate entry.
        for (const workspaceLineText of currentDisplayText.split('\n')) {
            appendSystemLog('error', workspaceLineText);
        }
    });
    workspaceErrorObserver.observe(transferErrorText, { childList: true, characterData: true, subtree: true });
}

// Handle error events from the window.
window.addEventListener('error', (workspaceErrorEvent) => {
    appendSystemLog('error', workspaceErrorEvent.message || 'Unhandled window error');
});
window.addEventListener('unhandledrejection', (workspaceRejectionEvent) => {
    // Record the outcome in the session log for later diagnosis.
    appendSystemLog('error', String(workspaceRejectionEvent.reason ?? 'Unhandled promise rejection'));
});

appendSystemLog('info', 'FileSync UI initialized');

if (hasWailsRuntime()) {
    // Import files or folders when dropped onto a folder row or the Synced Files workspace.
    OnFileDrop((workspaceDropX, workspaceDropY, workspaceFilePaths) => {
        // Find the element under the native file drop coordinates.
        const workspaceDropElement = document.elementFromPoint(workspaceDropX, workspaceDropY);
        // Look for a folder row to use as the import destination.
        const workspaceFolderRow = workspaceDropElement?.closest<HTMLElement>('[data-folder-path]');
        if (workspaceFolderRow?.dataset.folderPath !== undefined) {
            void importDroppedFiles(workspaceFilePaths, workspaceFolderRow.dataset.folderPath);
            return;
        }
        if (workspaceDropElement?.closest('.file-details')) {
            void importDroppedFiles(workspaceFilePaths, currentFolderPath);
        }
    }, true);

    // Display important backend milestones without exposing secrets or per-chunk noise.
    // Route backend diagnostics to the System Logs view.
    EventsOn('system-log', (workspaceLogEvent: BackendSystemLogEvent) => {
        // Keep recognized log severities and normalize unfamiliar values.
        const currentLogLevel: SystemLogLevel = ['info', 'warn', 'error'].includes(workspaceLogEvent.level)
            ? workspaceLogEvent.level
            : 'info';
        // Trim the source before formatting the diagnostic message.
        const currentEventSource = workspaceLogEvent.source?.trim();
        // Trim the log message before checking whether it is empty.
        const currentStatusMessage = workspaceLogEvent.message?.trim();
        if (!currentStatusMessage) return;
        appendSystemLog(currentLogLevel, currentEventSource ? `[${currentEventSource}] ${currentStatusMessage}` : currentStatusMessage);
    });

    // Show backend chunk telemetry while a file transfer is running.
    // Update the active transfer card with progress from Go.
    EventsOn('transfer-progress', (reportTransferProgress: TransferProgressEvent) => {
        renderTransferProgress(reportTransferProgress);
        if (reportTransferProgress.phase === 'complete' || reportTransferProgress.phase === 'failed') {
            // Include the chunk counts when logging a completed or failed transfer.
            const visibleDisplayLabel = `${reportTransferProgress.fileName} (${reportTransferProgress.chunksSent}/${reportTransferProgress.totalChunks} chunks)`;
            appendActivityFeedEntry(reportTransferProgress.phase === 'complete' ? 'Transfer' : 'Transfer Error', visibleDisplayLabel);
            if (reportTransferProgress.phase === 'failed') {
                appendSystemLog('error', `Transfer failed: ${visibleDisplayLabel}`);
            }
        }
    });

    // Update the workspace when the file watcher reports a change.
    EventsOn('file-change', (workspaceModifiedFile: string) => {
        void refreshSyncedFiles();
        addRecentActivity(workspaceModifiedFile);
        // Show this event in the live workspace activity feed.
        appendActivityFeedEntry('Watcher', workspaceModifiedFile);
        appendSystemLog('info', `File watcher event: ${workspaceModifiedFile}`);
    });

    // Show the verified receiver summary and refresh its workspace.
    EventsOn('file-received', (workspaceReceiptSummary: string) => {
        void refreshSyncedFiles();
        addRecentActivity(workspaceReceiptSummary);
        appendActivityFeedEntry('Receive', workspaceReceiptSummary);
    });

    // Show the final outcome of a background sync.
    EventsOn('auto-sync-result', (autoSyncMessage: string) => {
        void refreshSyncedFiles();
        addRecentActivity(autoSyncMessage);
        appendActivityFeedEntry('Auto-Sync', autoSyncMessage);
        // Record the outcome in the session log for later diagnosis.
        appendSystemLog('info', autoSyncMessage);
    });

    // Make the conflict visible in the activity history.
    EventsOn('conflict-detected', (workspaceFileName: string) => {
        appendActivityFeedEntry('Conflict', `Conflict detected for ${workspaceFileName}`);
        appendSystemLog('warn', `Synchronization conflict detected for ${workspaceFileName}`);
        void refreshSyncedFiles();
    });

    EventsOn('conflict-resolved', (workspaceFileName: string) => {
        appendActivityFeedEntry('Conflict', `Resolved conflict for ${workspaceFileName}`);
        void refreshSyncedFiles();
    });

    EventsOn('settings-updated', () => {
        void refreshWorkspaceSettings();
        // Reload the workspace listing from the file state on disk.
        void refreshSyncedFiles();
        appendSystemLog('info', 'Workspace settings updated');
    });
}

window.addEventListener('filesync:conflict-resolved', () => {
    void refreshSyncedFiles();
});

window.addEventListener('filesync:settings-updated', () => {
    void refreshWorkspaceSettings();
});

// Rabindra Neupane
void refreshRegistrationStatus();
// Refresh the registration and peer view every five seconds.
const registrationRefreshTimer = window.setInterval(() => { void refreshRegistrationStatus(); }, 5000);
// Update the pairing code countdown every second.
const pairingCountdownTimer = window.setInterval(renderPairingCountdown, 1000);
// Update the pairing lockout countdown every second.
const pairingLockoutTimer = window.setInterval(renderPairingLockout, 1000);
// Update the reconnect countdown every second.
const registrationRetryTimer = window.setInterval(renderRetryCountdown, 1000);
window.addEventListener('beforeunload', () => {
    window.clearInterval(registrationRefreshTimer);
    // Clear the pending timer before it can update this view again.
    window.clearInterval(pairingCountdownTimer);
    window.clearInterval(pairingLockoutTimer);
    window.clearInterval(registrationRetryTimer);
});

// Santosh Tripathee - sets up the Conflicts button, modal dialog, and toast notice (conflict-panel.ts)
setupConflictPanel();
setupArchivePanel();
setupSettingsPage();
