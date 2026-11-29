// Author: Rabindra Neupane
// Main FileSync window: file table, peers, live activity, and sync dock.
// Nisham, Rabindra and Santosh all have parts in here, marked by name below.

// Go functions from app.go that Wails makes available to the frontend
import {
    AddFiles,
    AddFolder,
    AddDroppedFilesToFolder,
    ArchiveSyncedFile,
    CancelActiveTransfer,
    CreateSyncFolder,
    DeleteSyncedFolder,
    ListSyncedFiles,
    MoveSyncedEntry,
    OpenSyncedFilesFolder,
    SaveSyncedFileToComputer,
    DiscoverDevices,
    SendFile,
    SyncFile,
    PullFile,
    ReconstructFile,
    GetChunkSize,
    SetChunkSize,
    GetAutoSync,
    SetAutoSync,
    SetTransferPaused,
    GetFileSyncStatuses,
    ConfigureCoordinator,
    GetRegistrationStatus,
    GetRegisteredDevices,
    StartCoordinatorPairing,
    GetCoordinatorPairingStatus,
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
    MoreHorizontal,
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
                <span class="local-node-label">LOCAL NODE</span>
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
                                    <th><span class="sr-only">File actions</span></th>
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
                    <div class="destination-heading">
                        <span id="selected-file-count" class="selection-pill">0 files selected</span>
                        <p id="sync-destination-status" role="status">Choose an online destination.</p>
                    </div>
                    <label class="auto-sync-toggle">
                        <input id="auto-sync-toggle" type="checkbox">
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
                        <ul id="transfer-queue-list"></ul>
                    </details>
                </section>
            </main>
            <main id="connections-panel" class="app-tab-panel" aria-labelledby="connections-tab" hidden>
                <div class="connections-heading">
                    <p>Configure this node, pair clients, and manage registered devices on your local network.</p>
                </div>
                <div class="connection-panel">
                    <fieldset class="role-options">
                        <legend>Node role</legend>
                        <label class="role-card">
                            <input type="radio" id="coordinator-mode" name="device-role">
                            <span><strong>Coordinator</strong><small>Manages device registry, pairing window, and chunk inventory.</small></span>
                        </label>
                        <label class="role-card">
                            <input type="radio" id="client-mode" name="device-role" checked>
                            <span><strong>Client</strong><small>Pairs with a coordinator using mutual TLS certificates.</small></span>
                        </label>
                    </fieldset>
                    <div class="setup-column">
                        <div id="client-connection-controls" class="setup-card">
                            <div class="setup-heading">
                                <h3>Connect to a coordinator</h3>
                                <p>Discover a coordinator on your LAN or enter its address.</p>
                            </div>
                            <div class="field-group">
                                <label for="coordinator-address">Coordinator address</label>
                                <input id="coordinator-address" placeholder="192.168.1.10:8080" autocomplete="off">
                            </div>
                            <button id="find-coordinator-button" class="btn-secondary" type="button">
                                <span id="search-coord-icon" class="icon-slot-16"></span>
                                <span>Find Coordinator</span>
                            </button>
                            <div id="coordinator-search-results" aria-live="polite"></div>
                            <div class="field-group">
                                <label id="pairing-code-label" for="pairing-code">Six-digit pairing code</label>
                                <input id="pairing-code" maxlength="6" inputmode="numeric" placeholder="000 000" autocomplete="one-time-code">
                            </div>
                            <p class="connection-guidance">Ask the coordinator to open a pairing window, then enter the code.</p>
                            <div id="pairing-lockout" class="pairing-lockout" aria-live="assertive" hidden></div>
                        </div>
                        <button id="save-coordinator-button" class="btn-primary" type="button">Connect</button>
                        <div id="coordinator-pairing-controls" class="setup-card" hidden>
                            <div class="setup-heading">
                                <h3>Pairing / Add Clients</h3>
                                <p>Open a 2-minute window so one or more devices can pair with this code.</p>
                            </div>
                            <button id="start-pairing-button" class="btn-secondary" type="button">Allow New Devices for 2 Minutes</button>
                            <div id="pairing-status" class="pairing-code-card" aria-live="polite">
                                <strong id="pairing-code-display">Pairing closed</strong>
                                <span id="pairing-countdown">Create a code when clients are ready.</span>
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
                            <h3>Registered devices</h3>
                            <p>Select an online peer as your sync target. <span id="registered-devices-status" class="registered-devices-status"></span></p>
                        </div>
                        <button id="registered-devices-button" class="btn-secondary refresh-button" type="button">
                            <span id="refresh-devices-icon" class="icon-slot-16 refresh-icon"></span>
                            <span class="refresh-label">Refresh</span>
                        </button>
                    </div>
                    <div id="connected-devices">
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

const liveActivityCard = document.getElementById('live-activity-card');
const workspaceActivityAnchor = document.getElementById('workspace-activity-anchor');
const localNodeCard = document.querySelector<HTMLElement>('.local-node-card');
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
    for (const [tabKey, config] of Object.entries(dashboardTabConfig) as [DashboardTab, typeof dashboardTabConfig[DashboardTab]][]) {
        const isActive = tabKey === selectedTab;
        const tabButton = document.getElementById(config.tabID);
        const panel = document.getElementById(config.panelID);
        if (panel) panel.hidden = !isActive;
        if (tabButton) {
            tabButton.classList.toggle('active-tab', isActive);
            tabButton.setAttribute('aria-selected', String(isActive));
        }
    }
    const activeConfig = dashboardTabConfig[selectedTab];
    const workspaceTitleElement = document.getElementById('workspace-title');
    if (workspaceTitleElement) workspaceTitleElement.textContent = activeConfig.title;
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
    // Choose the role reported by the backend instead of a pending unsaved UI selection.
    const roleInput = document.querySelector<HTMLInputElement>(ownDeviceIsCoordinator ? '#coordinator-mode' : '#client-mode');
    const roleCard = roleInput?.closest<HTMLElement>('.role-card');
    // Scroll the selected role into view and briefly highlight it for orientation.
    window.requestAnimationFrame(() => {
        roleCard?.scrollIntoView({ behavior: 'smooth', block: 'center' });
        roleCard?.classList.add('role-card-target');
        roleInput?.focus({ preventScroll: true });
        window.setTimeout(() => roleCard?.classList.remove('role-card-target'), 1400);
    });
}

localNodeCard?.addEventListener('click', openLocalNodeSettings);
localNodeCard?.addEventListener('keydown', (keyEvent: KeyboardEvent) => {
    // Support keyboard activation for the shortcut card.
    if (keyEvent.key !== 'Enter' && keyEvent.key !== ' ') return;
    keyEvent.preventDefault();
    openLocalNodeSettings();
});

const sidebarResizeHandle = document.getElementById('sidebar-resize-handle');
const minimumSidebarWidth = 200;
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
    const resizeSidebar = (moveEvent: PointerEvent) => setSidebarWidth(moveEvent.clientX);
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
    const searchResultsContainer = document.getElementById('coordinator-search-results');
    if (searchResultsContainer) searchResultsContainer.textContent = 'Searching for coordinators...';
    const searchButton = document.querySelector<HTMLButtonElement>('#find-coordinator-button');
    if (searchButton) searchButton.disabled = true;
    try {
        const discoveredDevices = await DiscoverDevices();
        if (showingDiscovery) renderDevices((discoveredDevices || []).filter(device => device.coordinator));
    } catch (discoveryError) {
        if (showingDiscovery && searchResultsContainer) searchResultsContainer.textContent = `Coordinator search failed: ${discoveryError}`;
    } finally {
        coordinatorSearchRunning = false;
        if (searchButton) searchButton.disabled = false;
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

type ListedDevice = { id: string; name: string; ip: string; port: number; online: boolean; lastSeen?: string; coordinator?: boolean };

// Rabindra Neupane
// Formats a device IP and port into a dialable host:port address, bracketing IPv6 addresses.
function listedDeviceAddress(device: ListedDevice): string {
    return device.ip.includes(':') ? `[${device.ip}]:${device.port}` : `${device.ip}:${device.port}`;
}

// Rabindra Neupane
// Updates the selected target peer (or all online peers) and syncs the choice to Go.
function selectSyncDestination(selectedValue: string) {
    const destinationStatusElement = document.getElementById('sync-destination-status');
    if (selectedValue === '__all__') {
        const onlinePeerCount = latestRegisteredDevices.filter(device => device.online && device.id !== ownDeviceID).length;
        selectedDeviceID = '__all__';
        selectedDeviceAddress = '__all__';
        if (destinationStatusElement) {
            destinationStatusElement.textContent = `Selected: All online peers (${onlinePeerCount})`;
        }
        document.querySelectorAll<HTMLElement>('#connected-devices .device').forEach(deviceCard => {
            deviceCard.classList.remove('selected-device');
        });
        renderPeerPicker(latestRegisteredDevices);
        updateTransferActionAvailability();
        void syncAutoSyncSetting();
        return;
    }
    const selectedDevice = latestRegisteredDevices.find(device => device.id === selectedValue && device.online);
    selectedDeviceID = selectedDevice?.id ?? null;
    selectedDeviceAddress = selectedDevice ? listedDeviceAddress(selectedDevice) : null;

    if (destinationStatusElement) {
        destinationStatusElement.textContent = selectedDevice
            ? `Selected: ${selectedDevice.name || 'Unknown device'} (${selectedDeviceAddress})`
            : 'Choose an online destination.';
    }
    document.querySelectorAll<HTMLElement>('#connected-devices .device').forEach(deviceCard => {
        deviceCard.classList.toggle('selected-device', deviceCard.dataset.deviceId === selectedDeviceID);
    });
    renderPeerPicker(latestRegisteredDevices);
    updateTransferActionAvailability();
    void syncAutoSyncSetting();
}

// Rabindra Neupane
// Refreshes the active sync destination readout when registered device availability changes.
function renderSyncDestinations(devices: ListedDevice[]) {
    latestRegisteredDevices = devices;
    const destinationStatusElement = document.getElementById('sync-destination-status');
    if (!destinationStatusElement) return;

    const onlinePeers = devices.filter(device => device.online && device.id !== ownDeviceID);
    if (selectedDeviceID === '__all__' && onlinePeers.length > 0) {
        selectedDeviceAddress = '__all__';
        destinationStatusElement.textContent = `Selected: All online peers (${onlinePeers.length})`;
        renderPeerPicker(devices);
        updateTransferActionAvailability();
        return;
    }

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
    const pickerTrigger = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    const peerPopover = document.getElementById('peer-picker-popover');
    if (!pickerTrigger || !peerPopover) return;

    const onlinePeers = devices.filter(device => device.online && device.id !== ownDeviceID);
    const chosenDevice = onlinePeers.find(device => device.id === selectedDeviceID);
    const triggerLabelText = selectedDeviceID === '__all__' && onlinePeers.length > 0
        ? `All online peers (${onlinePeers.length})`
        : chosenDevice
            ? `${chosenDevice.name || 'Unknown device'} — ${listedDeviceAddress(chosenDevice)}`
            : 'Select an online device';

    const labelSpan = document.createElement('span');
    labelSpan.className = 'peer-picker-label';
    labelSpan.textContent = triggerLabelText;
    const chevronSlot = document.createElement('span');
    chevronSlot.className = 'icon-slot-16 peer-picker-chevron';
    chevronSlot.appendChild(createLucideIcon(ChevronDown, { size: 15 }));
    pickerTrigger.replaceChildren(labelSpan, chevronSlot);
    peerPopover.replaceChildren();

    if (onlinePeers.length === 0) {
        const emptyNotice = document.createElement('p');
        emptyNotice.className = 'muted-text';
        emptyNotice.textContent = 'No online peers are available.';
        peerPopover.appendChild(emptyNotice);
        return;
    }

    if (onlinePeers.length > 1) {
        const allPeersOption = document.createElement('button');
        allPeersOption.type = 'button';
        allPeersOption.className = 'peer-option';
        allPeersOption.classList.toggle('is-selected', selectedDeviceID === '__all__');
        allPeersOption.setAttribute('role', 'option');
        allPeersOption.setAttribute('aria-selected', String(selectedDeviceID === '__all__'));
        const statusDot = document.createElement('span');
        statusDot.className = 'peer-dot';
        const optionCopy = document.createElement('span');
        const optionTitle = document.createElement('strong');
        optionTitle.textContent = `All online peers (${onlinePeers.length})`;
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

    for (const peerDevice of onlinePeers) {
        const peerOption = document.createElement('button');
        peerOption.type = 'button';
        peerOption.className = 'peer-option';
        peerOption.classList.toggle('is-selected', peerDevice.id === selectedDeviceID);
        peerOption.setAttribute('role', 'option');
        peerOption.setAttribute('aria-selected', String(peerDevice.id === selectedDeviceID));
        const statusDot = document.createElement('span');
        statusDot.className = 'peer-dot';
        const optionCopy = document.createElement('span');
        const deviceTitle = document.createElement('strong');
        deviceTitle.textContent = peerDevice.name || 'Unknown device';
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
    const pickerTrigger = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    const popoverToggleEvent = toggleEventSource as ToggleEvent;
    pickerTrigger?.setAttribute('aria-expanded', String(popoverToggleEvent.newState === 'open'));
});

// Rabindra Neupane
// Formats an ISO timestamp into a short readable date and time for device tooltips.
function formatLastSeen(lastSeen: string): string {
    const lastSeenDate = new Date(lastSeen);
    if (Number.isNaN(lastSeenDate.getTime())) return lastSeen;
    return new Intl.DateTimeFormat(undefined, {
        year: 'numeric',
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
        second: '2-digit',
        timeZoneName: 'short'
    }).format(lastSeenDate);
}

// Rabindra Neupane
// Renders discovered coordinators or registered peer cards in the Connections tab.
function renderDevices(devices: ListedDevice[]) {
    const containerID = showingDiscovery ? 'coordinator-search-results' : 'connected-devices';
    const devicesContainer = document.getElementById(containerID);
    if (!devicesContainer) return;
    const previousSelectedAddress = selectedDeviceAddress;
    if (!showingDiscovery) selectedDeviceAddress = null;
    devicesContainer.replaceChildren();
    const peerDevices = devices
        .filter(device => !ownDeviceID || device.id !== ownDeviceID)
        .sort((firstDevice, secondDevice) => Number(secondDevice.online) - Number(firstDevice.online));
    if (peerDevices.length === 0) {
        if (!showingDiscovery) renderSyncDestinations([]);
        devicesContainer.textContent = showingDiscovery ? 'No coordinator found. Start one on another computer or enter its address manually.' : 'No other registered devices yet.';
        return;
    }
    for (const peerDevice of peerDevices) {
        const deviceAddress = listedDeviceAddress(peerDevice);
        const deviceButton = document.createElement('button');
        deviceButton.type = 'button';
        deviceButton.className = 'device';
        deviceButton.dataset.deviceId = peerDevice.id;
        deviceButton.disabled = !peerDevice.online;
        if (peerDevice.lastSeen) deviceButton.title = `Last seen: ${formatLastSeen(peerDevice.lastSeen)}\nDevice ID: ${peerDevice.id}`;
        if (showingDiscovery) {
            appendDetailRows(deviceButton, [
                ['Coordinator', peerDevice.name || 'Unknown device'],
                ['Address', deviceAddress],
                ['Status', 'Available — click to select']
            ]);
            deviceButton.addEventListener('click', () => {
                const coordinatorModeCheckbox = document.querySelector<HTMLInputElement>('#coordinator-mode');
                const clientModeCheckbox = document.querySelector<HTMLInputElement>('#client-mode');
                const coordinatorAddressInput = document.querySelector<HTMLInputElement>('#coordinator-address');
                if (!coordinatorModeCheckbox || !coordinatorAddressInput) return;
                coordinatorModeCheckbox.checked = false;
                if (clientModeCheckbox) clientModeCheckbox.checked = true;
                coordinatorAddressInput.disabled = false;
                coordinatorAddressInput.value = deviceAddress;
                registrationSettingsEdited = true;
                updateCoordinatorSecurityControls(false);
                const registrationStatusElement = document.getElementById('registration-status');
                if (registrationStatusElement) registrationStatusElement.textContent = 'Coordinator selected. Enter its pairing code and click Connect.';
            });
            devicesContainer.appendChild(deviceButton);
            continue;
        }
        appendDetailRows(deviceButton, [
            ['Device name', peerDevice.name || 'Unknown device'],
            ['Device ID', peerDevice.id || 'Not assigned'],
            ['Address', deviceAddress],
            ['Status', peerDevice.online ? 'Online' : 'Offline'],
            ['Role', peerDevice.coordinator ? 'Coordinator' : 'Client']
        ]);
        const isDeviceSelected = selectedDeviceID ? peerDevice.id === selectedDeviceID : deviceAddress === previousSelectedAddress;
        if (isDeviceSelected && peerDevice.online) {
            selectedDeviceAddress = deviceAddress;
            deviceButton.classList.add('selected-device');
        }
        deviceButton.addEventListener('click', () => {
            if (!peerDevice.online) return;
            const deselectingDevice = selectedDeviceID === peerDevice.id;
            selectedDeviceID = deselectingDevice ? null : (peerDevice.id || null);
            selectedDeviceAddress = deselectingDevice ? null : deviceAddress;
            devicesContainer.querySelectorAll('.device').forEach(deviceElement => deviceElement.classList.remove('selected-device'));
            if (!deselectingDevice) deviceButton.classList.add('selected-device');
            renderSyncDestinations(peerDevices);
            void syncAutoSyncSetting();
        });
        const deviceEntry = document.createElement('div');
        deviceEntry.className = 'device-entry';
        deviceEntry.appendChild(deviceButton);
        if (ownDeviceIsCoordinator && !peerDevice.coordinator) {
            const removeButton = document.createElement('button');
            removeButton.type = 'button';
            removeButton.className = 'remove-device-button';
            removeButton.append(createLucideIcon(Trash2, { size: 13 }), document.createTextNode('Remove device'));
            removeButton.addEventListener('click', async () => {
                if (!window.confirm(`Remove ${peerDevice.name || 'this device'} from the coordinator?`)) return;
                removeButton.disabled = true;
                try {
                    await RemoveRegisteredDevice(peerDevice.id);
                    if (selectedDeviceID === peerDevice.id) {
                        selectedDeviceID = null;
                        selectedDeviceAddress = null;
                    }
                    await refreshRegistration();
                } catch (removalError) {
                    window.alert(`Cannot remove device: ${removalError}`);
                    removeButton.disabled = false;
                }
            });
            deviceEntry.appendChild(removeButton);
        }
        devicesContainer.appendChild(deviceEntry);
    }
    if (!showingDiscovery) renderSyncDestinations(peerDevices);
}

// Rabindra Neupane
// Appends label/value metadata rows inside a registration or device card container.
function appendDetailRows(targetContainer: HTMLElement, detailRows: string[][]) {
    targetContainer.replaceChildren();
    for (const [detailLabel, detailValue] of detailRows) {
        const detailRow = document.createElement('div');
        detailRow.className = 'registration-detail-row';

        const labelElement = document.createElement('span');
        labelElement.className = 'registration-detail-label';
        labelElement.textContent = `${detailLabel}:`;

        const valueElement = document.createElement('span');
        valueElement.className = 'registration-detail-value';
        valueElement.textContent = detailValue;

        detailRow.append(labelElement, valueElement);
        targetContainer.appendChild(detailRow);
    }
}

// Rabindra Neupane
// Turns raw coordinator/TLS error strings into plain guidance for the user.
function friendlyConnectionError(connectionError: unknown): string {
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
    const statusDot = document.getElementById('connection-tab-status');
    const connectionBanner = document.getElementById('connection-banner');
    const bannerMessage = document.getElementById('connection-banner-message');
    statusDot?.classList.toggle('status-online', registrationStatus.registered);
    statusDot?.classList.toggle('status-attention', !registrationStatus.registered);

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

    pairingAttemptsRemaining = registrationStatus.pairingAttemptsRemaining ?? 5;
    pairingBlockedUntil = registrationStatus.pairingBlockedUntil
        ? new Date(registrationStatus.pairingBlockedUntil).getTime()
        : 0;
    registrationRetryUntil = !registrationStatus.registered && registrationStatus.retryInSeconds > 0
        ? Date.now() + registrationStatus.retryInSeconds * 1000
        : 0;
    renderPairingLockout();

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
        'revoked': 'Registration removed — pair this device again'
    };
    const statusLabel = stateMessages[registrationStatus.state]
        ?? (registrationStatus.lastError ? friendlyConnectionError(registrationStatus.lastError) : 'Connecting');
    appendDetailRows(registrationContainer, [
        ['Role', registrationStatus.coordinator ? 'Coordinator' : 'Client'],
        ['Device name', registrationStatus.deviceName || 'Unknown device'],
        ['Coordinator', registrationStatus.coordinator ? registrationStatus.coordinatorAddress || 'This device' : registrationStatus.coordinatorAddress || 'Not selected'],
        ['Status', statusLabel],
        ['Device ID', registrationStatus.deviceId || 'Not assigned']
    ]);

    const connectionHelpContainer = document.getElementById('connection-help');
    if (connectionHelpContainer) {
        connectionHelpContainer.replaceChildren();
        if (!registrationStatus.registered && registrationStatus.lastError) {
            const retryMessage = document.createElement('p');
            retryMessage.id = 'registration-retry-message';
            retryMessage.textContent = pairingBlockedUntil > Date.now()
                ? 'Registration is paused until the lockout timer reaches zero.'
                : registrationStatus.state === 'pairing-required' || registrationStatus.state === 'revoked'
                    ? 'Automatic registration is paused until a new pairing code is submitted.'
                    : registrationStatus.retryInSeconds > 0
                        ? `Registration will retry automatically in about ${registrationStatus.retryInSeconds} seconds.`
                        : 'Registration will retry automatically.';
            const technicalDetails = document.createElement('details');
            const summaryLabel = document.createElement('summary');
            summaryLabel.textContent = 'Technical details';
            const technicalError = document.createElement('pre');
            technicalError.textContent = registrationStatus.lastError;
            technicalDetails.append(summaryLabel, technicalError);
            connectionHelpContainer.append(retryMessage, technicalDetails);
            renderRegistrationRetryCountdown();
        }
    }
}

const hasWailsGo = () => Boolean((window as { go?: unknown }).go);
const hasWailsRuntime = () => Boolean((window as { runtime?: unknown }).runtime);

// Rabindra Neupane
// Fetches registration state and registered peers from Go and refreshes the UI.
async function refreshRegistration() {
    if (!hasWailsGo()) {
        localRegistrationIsReady = false;
        const registrationStatusLabel = document.getElementById('registration-status');
        if (registrationStatusLabel) registrationStatusLabel.textContent = 'Run via FileSync.exe or wails dev to connect to coordinator.';
        const sidebarDeviceName = document.getElementById('sidebar-device-name');
        const sidebarDeviceAddress = document.getElementById('sidebar-device-address');
        if (sidebarDeviceName) sidebarDeviceName.textContent = 'Local Preview';
        if (sidebarDeviceAddress) sidebarDeviceAddress.textContent = 'Offline mode';
        const connectionBanner = document.getElementById('connection-banner');
        if (connectionBanner) connectionBanner.hidden = false;
        const emptyStateContainer = document.getElementById('file-empty-state');
        const fileTableScroll = document.getElementById('file-table-scroll');
        if (fileTableScroll) fileTableScroll.hidden = true;
        if (emptyStateContainer) emptyStateContainer.hidden = false;
        const fileListStatus = document.getElementById('file-list-status');
        if (fileListStatus) fileListStatus.textContent = '0 files in Synced Files';
        renderPeerPicker([]);
        updateTransferActionAvailability();
        return;
    }
    if (registrationRefreshRunning) return;
    registrationRefreshRunning = true;
    const registrationStatusLabel = document.getElementById('registration-status');
    try {
        const registrationStatus = await GetRegistrationStatus();
        ownDeviceID = registrationStatus.deviceId;
        ownDeviceName = registrationStatus.deviceName;
        ownDeviceAddress = registrationStatus.localAddress;
        ownDeviceIsCoordinator = registrationStatus.coordinator;
        localRegistrationIsReady = registrationStatus.registered;

        // Log registration only when its meaningful state changes, not on every five-second refresh.
        const registrationStateKey = [
            registrationStatus.coordinator ? 'coordinator' : 'client',
            registrationStatus.configured ? 'configured' : 'not-configured',
            registrationStatus.registered ? 'registered' : 'not-registered',
            registrationStatus.state || '',
        ].join(':');
        if (registrationStateKey !== lastLoggedRegistrationState) {
            lastLoggedRegistrationState = registrationStateKey;
            const roleName = registrationStatus.coordinator ? 'Coordinator' : 'Client';
            if (registrationStatus.registered) {
                appendSystemLog('info', `${roleName} registration is active and authenticated`);
            } else if (registrationStatus.configured) {
                appendSystemLog('warn', `${roleName} registration is configured but not connected`);
            } else {
                appendSystemLog('info', `${roleName} role selected; registration is not configured`);
            }
        }

        const sidebarDeviceName = document.getElementById('sidebar-device-name');
        const sidebarDeviceAddress = document.getElementById('sidebar-device-address');
        const sidebarRoleBadge = document.getElementById('sidebar-role');
        const connectionDot = document.getElementById('connection-tab-status');
        if (sidebarDeviceName) sidebarDeviceName.textContent = registrationStatus.deviceName || 'This device';
        if (sidebarDeviceAddress) sidebarDeviceAddress.textContent = registrationStatus.localAddress || 'Address unavailable';
        if (sidebarRoleBadge) sidebarRoleBadge.textContent = registrationStatus.coordinator ? 'Coordinator' : 'Client';
        if (connectionDot) {
            connectionDot.classList.toggle('status-online', registrationStatus.registered);
            connectionDot.classList.toggle('status-attention', !registrationStatus.registered && registrationStatus.configured);
        }

        const coordinatorModeCheckbox = document.querySelector<HTMLInputElement>('#coordinator-mode');
        const clientModeCheckbox = document.querySelector<HTMLInputElement>('#client-mode');
        const coordinatorAddressInput = document.querySelector<HTMLInputElement>('#coordinator-address');
        if (!registrationSettingsLoaded && !registrationSettingsEdited && coordinatorModeCheckbox && coordinatorAddressInput) {
            coordinatorModeCheckbox.checked = registrationStatus.coordinator;
            if (clientModeCheckbox) clientModeCheckbox.checked = !registrationStatus.coordinator;
            coordinatorAddressInput.value = '';
            coordinatorAddressInput.disabled = coordinatorModeCheckbox.checked;
        }
        const displayedCoordinatorMode = registrationSettingsEdited
            ? (coordinatorModeCheckbox?.checked ?? registrationStatus.coordinator)
            : registrationStatus.coordinator;
        updateCoordinatorSecurityControls(displayedCoordinatorMode);
        registrationSettingsLoaded = true;
        if (registrationStatusLabel) {
            renderRegistrationStatus(registrationStatusLabel, registrationStatus);
            showPendingRole(displayedCoordinatorMode);
        }
        if ((!registrationStatus.configured || !registrationStatus.registered) && !showingDiscovery) renderDevices([]);
        if (registrationStatus.configured && registrationStatus.registered && !showingDiscovery) {
            const registeredDevices = await GetRegisteredDevices();
            if (!showingDiscovery) renderDevices(registeredDevices);
        }
        if (registrationStatus.registered && !registrationStatus.coordinator) {
            const pairingCodeField = document.querySelector<HTMLInputElement>('#pairing-code');
            if (pairingCodeField) pairingCodeField.value = '';
        }
        if (registrationStatus.coordinator) await refreshPairingStatus();
    } catch (registrationError) {
        localRegistrationIsReady = false;
        const registrationErrorMessage = friendlyConnectionError(registrationError);
        const registrationErrorKey = `error:${registrationErrorMessage}`;
        if (registrationErrorKey !== lastLoggedRegistrationState) {
            lastLoggedRegistrationState = registrationErrorKey;
            appendSystemLog('error', `Registration: ${registrationErrorMessage}`);
        }
        if (registrationStatusLabel) registrationStatusLabel.textContent = friendlyConnectionError(registrationError);
        showConnectionHelp(registrationError);
        if (!showingDiscovery) {
            selectedDeviceAddress = null;
            const devicesContainer = document.getElementById('connected-devices');
            if (devicesContainer) devicesContainer.textContent = 'Coordinator unavailable. Registration will retry automatically.';
        }
        updateTransferActionAvailability();
    } finally {
        registrationRefreshRunning = false;
        updateTransferActionAvailability();
    }
}

const coordinatorModeInput = document.querySelector<HTMLInputElement>('#coordinator-mode');
const clientModeInput = document.querySelector<HTMLInputElement>('#client-mode');
const coordinatorAddressInput = document.querySelector<HTMLInputElement>('#coordinator-address');
const pairingCodeInput = document.querySelector<HTMLInputElement>('#pairing-code');
const startPairingButton = document.querySelector<HTMLButtonElement>('#start-pairing-button');
const saveCoordinatorButton = document.querySelector<HTMLButtonElement>('#save-coordinator-button');

// Rabindra Neupane
// Disables pairing inputs and shows a countdown while client pairing is locked out.
function renderPairingLockout() {
    const lockoutBanner = document.getElementById('pairing-lockout');
    const clientSelected = clientModeInput?.checked ?? false;
    const remainingSeconds = Math.max(0, Math.ceil((pairingBlockedUntil - Date.now()) / 1000));
    const pairingBlocked = clientSelected && remainingSeconds > 0;
    if (!lockoutBanner) return;

    if (pairingCodeInput) pairingCodeInput.disabled = pairingBlocked;
    if (saveCoordinatorButton) saveCoordinatorButton.disabled = pairingBlocked;
    lockoutBanner.hidden = !pairingBlocked;

    if (pairingBlocked) {
        const remainingMinutes = Math.floor(remainingSeconds / 60);
        const formattedSeconds = String(remainingSeconds % 60).padStart(2, '0');
        lockoutBanner.replaceChildren();
        const lockoutHeading = document.createElement('strong');
        lockoutHeading.textContent = 'Too many incorrect pairing attempts.';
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
    const retryMessageElement = document.getElementById('registration-retry-message');
    if (!retryMessageElement || pairingBlockedUntil > Date.now() || registrationRetryUntil <= 0) return;
    const remainingSeconds = Math.max(0, Math.ceil((registrationRetryUntil - Date.now()) / 1000));
    retryMessageElement.textContent = remainingSeconds > 0
        ? `Registration will retry automatically in ${remainingSeconds} ${remainingSeconds === 1 ? 'second' : 'seconds'}.`
        : 'Registration retrying now...';
}

// Rabindra Neupane
// Shows raw connection error details inside a collapsible panel.
function showConnectionHelp(connectionError: unknown) {
    const connectionHelpContainer = document.getElementById('connection-help');
    if (!connectionHelpContainer) return;
    connectionHelpContainer.replaceChildren();
    const technicalDetails = document.createElement('details');
    const summaryLabel = document.createElement('summary');
    summaryLabel.textContent = 'Technical details';
    const technicalError = document.createElement('pre');
    technicalError.textContent = String(connectionError ?? 'No additional details.');
    technicalDetails.append(summaryLabel, technicalError);
    connectionHelpContainer.append(technicalDetails);
}

// Rabindra Neupane
// Previews the selected device role in the status card before changes are saved.
function showPendingRole(isCoordinator: boolean) {
    if (!registrationSettingsEdited) return;
    const registrationStatusContainer = document.getElementById('registration-status');
    if (!registrationStatusContainer) return;

    const selectedRole = isCoordinator ? 'Coordinator' : 'Client';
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
    const clientControls = document.getElementById('client-connection-controls');
    const coordinatorControls = document.getElementById('coordinator-pairing-controls');
    const coordinatorStarted = isCoordinator && ownDeviceIsCoordinator && !registrationSettingsEdited;
    if (clientControls) clientControls.hidden = isCoordinator;
    if (coordinatorControls) coordinatorControls.hidden = !coordinatorStarted;
    if (coordinatorModeInput) coordinatorModeInput.checked = isCoordinator;
    if (clientModeInput) clientModeInput.checked = !isCoordinator;
    if (coordinatorAddressInput) coordinatorAddressInput.disabled = isCoordinator;
    if (saveCoordinatorButton) {
        saveCoordinatorButton.textContent = isCoordinator ? 'Start Coordinator' : 'Connect';
        saveCoordinatorButton.hidden = coordinatorStarted;
        if (isCoordinator && coordinatorControls) coordinatorControls.before(saveCoordinatorButton);
        if (!isCoordinator && clientControls) clientControls.append(saveCoordinatorButton);
    }
    showPendingRole(isCoordinator);
}

// Rabindra Neupane
// Updates the coordinator pairing window countdown every second.
function renderPairingCountdown() {
    const pairingCodeDisplay = document.getElementById('pairing-code-display');
    const pairingCountdown = document.getElementById('pairing-countdown');
    if (!pairingCodeDisplay || !pairingCountdown || !activePairingCode || pairingExpiresAt <= 0) return;

    const remainingSeconds = Math.max(0, Math.ceil((pairingExpiresAt - Date.now()) / 1000));
    if (remainingSeconds === 0) {
        pairingCodeDisplay.textContent = 'Pairing closed';
        pairingCountdown.textContent = 'Code expired. Create another code when the client is ready.';
        activePairingCode = '';
        pairingExpiresAt = 0;
        return;
    }
    const remainingMinutes = Math.floor(remainingSeconds / 60);
    const formattedSeconds = String(remainingSeconds % 60).padStart(2, '0');
    pairingCodeDisplay.textContent = activePairingCode.replace(/(\d{3})(\d{3})/, '$1 $2');
    pairingCountdown.textContent = `${remainingMinutes}:${formattedSeconds} remaining`;
}

// Rabindra Neupane
// Reads the active coordinator pairing code and expiration time from Go.
async function refreshPairingStatus() {
    const pairingCodeDisplay = document.getElementById('pairing-code-display');
    const pairingCountdown = document.getElementById('pairing-countdown');
    if (!pairingCodeDisplay || !pairingCountdown) return;
    try {
        const pairingStatus = await GetCoordinatorPairingStatus();
        if (!pairingStatus.active) {
            activePairingCode = '';
            pairingExpiresAt = 0;
            pairingCodeDisplay.textContent = 'Pairing closed';
            pairingCountdown.textContent = 'Create a code when the client is ready.';
            return;
        }
        activePairingCode = pairingStatus.code ?? '';
        pairingExpiresAt = pairingStatus.expiresAt ? new Date(pairingStatus.expiresAt).getTime() : 0;
        renderPairingCountdown();
    } catch (pairingStatusError) {
        pairingCodeDisplay.textContent = 'Pairing unavailable';
        pairingCountdown.textContent = friendlyConnectionError(pairingStatusError);
    }
}

coordinatorModeInput?.addEventListener('change', () => {
    registrationSettingsEdited = true;
    updateCoordinatorSecurityControls(coordinatorModeInput.checked);
});

// Stops coordinator-only services as soon as the user intentionally selects Client.
async function switchToClientMode() {
    // Keep the role controls stable while the backend saves the new client state.
    if (saveCoordinatorButton) saveCoordinatorButton.disabled = true;
    try {
        // Clear the local coordinator configuration before the user chooses a remote coordinator.
        await ConfigureCoordinator(false, '', '');
        registrationSettingsEdited = false;
        showingDiscovery = false;
        if (pairingCodeInput) pairingCodeInput.value = '';
        // Reload Local Node and role details from the backend's confirmed state.
        await refreshRegistration();
    } catch (roleChangeError) {
        // Restore the coordinator option when the requested role transition cannot be saved.
        if (coordinatorModeInput) coordinatorModeInput.checked = true;
        if (clientModeInput) clientModeInput.checked = false;
        updateCoordinatorSecurityControls(true);
        const registrationStatusLabel = document.getElementById('registration-status');
        if (registrationStatusLabel) registrationStatusLabel.textContent = friendlyConnectionError(roleChangeError);
    } finally {
        // Re-enable the action after the saved role is reflected in the interface.
        if (saveCoordinatorButton) saveCoordinatorButton.disabled = false;
    }
}

clientModeInput?.addEventListener('change', () => {
    registrationSettingsEdited = true;
    if (clientModeInput.checked && coordinatorAddressInput) coordinatorAddressInput.value = '';
    updateCoordinatorSecurityControls(!clientModeInput.checked);
    if (clientModeInput.checked) void switchToClientMode();
});
coordinatorAddressInput?.addEventListener('input', () => {
    registrationSettingsEdited = true;
    showPendingRole(false);
});
pairingCodeInput?.addEventListener('input', () => {
    pairingCodeInput.value = pairingCodeInput.value.replace(/\D/g, '').slice(0, 6);
    registrationSettingsEdited = true;
});
saveCoordinatorButton?.addEventListener('click', async () => {
    saveCoordinatorButton.disabled = true;
    try {
        await ConfigureCoordinator(coordinatorModeInput?.checked ?? false, coordinatorAddressInput?.value ?? '', pairingCodeInput?.value ?? '');
        registrationSettingsEdited = false;
        showingDiscovery = false;
        const searchResultsContainer = document.getElementById('coordinator-search-results');
        if (searchResultsContainer) searchResultsContainer.replaceChildren();
        await refreshRegistration();
    } catch (configurationError) {
        const registrationStatusLabel = document.getElementById('registration-status');
        if (registrationStatusLabel) registrationStatusLabel.textContent = friendlyConnectionError(configurationError);
        showConnectionHelp(configurationError);
    } finally {
        saveCoordinatorButton.disabled = false;
        renderPairingLockout();
    }
});

startPairingButton?.addEventListener('click', async () => {
    const originalButtonLabel = startPairingButton.textContent;
    startPairingButton.disabled = true;
    startPairingButton.textContent = 'Creating code...';
    try {
        await StartCoordinatorPairing();
        await refreshPairingStatus();
    } catch (pairingStartError) {
        const pairingCodeDisplay = document.getElementById('pairing-code-display');
        const pairingCountdown = document.getElementById('pairing-countdown');
        if (pairingCodeDisplay) pairingCodeDisplay.textContent = 'Cannot create code';
        if (pairingCountdown) pairingCountdown.textContent = friendlyConnectionError(pairingStartError);
    } finally {
        startPairingButton.disabled = false;
        startPairingButton.textContent = originalButtonLabel;
    }
});

document.getElementById('registered-devices-button')?.addEventListener('click', async () => {
    const refreshButton = document.querySelector<HTMLButtonElement>('#registered-devices-button');
    const refreshLabel = refreshButton?.querySelector<HTMLElement>('.refresh-label');
    const devicesContainer = document.getElementById('connected-devices');
    const refreshStatusElement = document.getElementById('registered-devices-status');
    if (refreshButton) {
        refreshButton.disabled = true;
        refreshButton.classList.add('is-refreshing');
    }
    if (refreshLabel) refreshLabel.textContent = 'Refreshing...';
    if (refreshStatusElement) refreshStatusElement.textContent = '· Checking coordinator...';
    devicesContainer?.classList.add('is-refreshing');

    showingDiscovery = false;
    const searchResultsContainer = document.getElementById('coordinator-search-results');
    if (searchResultsContainer) searchResultsContainer.replaceChildren();

    const refreshStartedAt = Date.now();
    try {
        if (hasWailsGo()) {
            const registrationStatus = await GetRegistrationStatus();
            const registrationStatusLabel = document.getElementById('registration-status');
            if (registrationStatusLabel) renderRegistrationStatus(registrationStatusLabel, registrationStatus);
            if (!registrationStatus.configured || !registrationStatus.registered) {
                renderDevices([]);
            } else {
                const registeredDevices = await GetRegisteredDevices();
                renderDevices(registeredDevices);
            }
        }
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
const selectedFileNames = new Set<string>();
let selectionSource = 'Synced Files';
const recentFileActivity = document.getElementById('recent-activity');
const transferErrorDetails = document.querySelector<HTMLDetailsElement>('#transfer-error-details');
const transferErrorText = document.querySelector<HTMLElement>('#transfer-error-text');

let transferInProgress = false;
let transferPaused = false;
let transferCancellationRequested = false;

type TransferProgressEvent = {
    fileName: string;
    address: string;
    phase: string;
    chunksSent: number;
    totalChunks: number;
    bytesSent: number;
    totalBytes: number;
};

type TransferQueueEntry = {
    label: string;
    state: string;
};

const transferProgressPanel = document.querySelector<HTMLElement>('#transfer-progress-panel');
const transferProgressTitle = document.querySelector<HTMLElement>('#transfer-progress-title');
const transferProgressDetail = document.querySelector<HTMLElement>('#transfer-progress-detail');
const transferProgressTrack = document.querySelector<HTMLElement>('.transfer-progress-track');
const transferProgressBar = document.querySelector<HTMLElement>('#transfer-progress-bar');
const pauseTransferButton = document.querySelector<HTMLButtonElement>('#pause-transfer-button');
const cancelTransferButton = document.querySelector<HTMLButtonElement>('#cancel-transfer-button');
const transferQueue = document.querySelector<HTMLDetailsElement>('#transfer-queue');
const transferQueueCount = document.querySelector<HTMLElement>('#transfer-queue-count');
const transferQueueList = document.querySelector<HTMLUListElement>('#transfer-queue-list');
let transferQueueEntries: TransferQueueEntry[] = [];

// Formats byte totals so live transfer details stay readable for large files.
function formatTransferBytes(byteCount: number): string {
    if (byteCount < 1024) return `${byteCount} B`;
    if (byteCount < 1024 * 1024) return `${Math.round(byteCount / 1024)} KiB`;
    return `${(byteCount / (1024 * 1024)).toFixed(1)} MiB`;
}

// Displays one backend progress update in the compact transfer panel.
function renderTransferProgress(progress: TransferProgressEvent) {
    const percent = progress.totalBytes > 0
        ? Math.min(100, Math.round((progress.bytesSent / progress.totalBytes) * 100))
        : progress.totalChunks > 0 ? Math.min(100, Math.round((progress.chunksSent / progress.totalChunks) * 100)) : 0;
    if (transferProgressPanel) transferProgressPanel.hidden = false;
    if (transferProgressTitle) transferProgressTitle.textContent = `${progress.phase}: ${progress.fileName}`;
    if (transferProgressDetail) {
        transferProgressDetail.textContent = progress.totalChunks > 0
            ? `${progress.chunksSent} of ${progress.totalChunks} chunks · ${formatTransferBytes(progress.bytesSent)} of ${formatTransferBytes(progress.totalBytes)}`
            : `${formatTransferBytes(progress.bytesSent)} transferred`;
    }
    if (transferProgressBar) transferProgressBar.style.width = `${percent}%`;
    if (transferProgressTrack) transferProgressTrack.setAttribute('aria-valuenow', String(percent));
}

// Renders each queued file so users can follow multi-file transfers.
function renderTransferQueue() {
    if (!transferQueue || !transferQueueList || !transferQueueCount) return;
    transferQueue.hidden = transferQueueEntries.length === 0;
    transferQueueCount.textContent = transferQueueEntries.length === 1 ? '1 transfer' : `${transferQueueEntries.length} transfers`;
    transferQueueList.replaceChildren(...transferQueueEntries.map(queueEntry => {
        const item = document.createElement('li');
        const name = document.createElement('span');
        const state = document.createElement('span');
        name.textContent = queueEntry.label;
        state.textContent = queueEntry.state;
        item.append(name, state);
        return item;
    }));
}

// Updates one queue item after its transfer state changes.
function setTransferQueueState(label: string, state: string) {
    const queueEntry = transferQueueEntries.find(entry => entry.label === label);
    if (queueEntry) queueEntry.state = state;
    renderTransferQueue();
}

// Rabindra Neupane
// Disables transfer action buttons while a sync, pull, or recovery is running.
function setTransferBusy(isBusy: boolean) {
    transferInProgress = isBusy;
    if (!isBusy) {
        transferPaused = false;
        if (pauseTransferButton) pauseTransferButton.textContent = 'Pause';
        if (pauseTransferButton) pauseTransferButton.disabled = true;
        if (cancelTransferButton) cancelTransferButton.disabled = true;
    }
    updateTransferActionAvailability();
}

const autoSyncCheckbox = document.querySelector<HTMLInputElement>('#auto-sync-toggle');
const chunkSizeReadout = document.getElementById('chunk-size-readout');
const chunkPills = Array.from(document.querySelectorAll<HTMLButtonElement>('#chunk-size-pills .chunk-pill'));
const pullFileButton = document.querySelector<HTMLButtonElement>('#pull-file-button');
const reconstructFileButton = document.querySelector<HTMLButtonElement>('#reconstruct-file-button');

// Updates action availability so the next required step is clear before a transfer starts.
function updateTransferActionAvailability() {
    const hasSelectedFiles = selectedFileNames.size > 0;
    const hasDestination = Boolean(selectedDeviceAddress);
    const hasSpecificDestination = hasDestination && selectedDeviceID !== '__all__';
    const canTransfer = !transferInProgress && localRegistrationIsReady && hasSelectedFiles && hasDestination;
    const canPull = !transferInProgress && localRegistrationIsReady && hasSelectedFiles && hasSpecificDestination;
    const canReconstruct = !transferInProgress && hasSelectedFiles;
    const actionStates: Array<[string, boolean, string]> = [
        ['sync-now-button', canTransfer, canTransfer ? 'Sync the selected files' : 'Select file(s), connect this device, and choose an online destination'],
        ['send-whole-file-button', canTransfer, canTransfer ? 'Send the selected files as whole-file benchmarks' : 'Select file(s), connect this device, and choose an online destination'],
        ['pull-file-button', canPull, canPull ? 'Pull selected files from the chosen peer' : 'Select file(s) and one specific online peer'],
        ['reconstruct-file-button', canReconstruct, canReconstruct ? 'Reconstruct and verify selected files' : 'Select file(s) to reconstruct and verify']
    ];
    for (const [buttonID, enabled, hint] of actionStates) {
        const actionButton = document.querySelector<HTMLButtonElement>(`#${buttonID}`);
        if (!actionButton) continue;
        actionButton.disabled = !enabled;
        actionButton.title = hint;
    }
    if (autoSyncCheckbox) {
        autoSyncCheckbox.disabled = !localRegistrationIsReady || !hasDestination;
        autoSyncCheckbox.title = autoSyncCheckbox.disabled
            ? 'Choose an online destination after connecting this device'
            : 'Automatically sync future file changes to the selected destination';
    }
}

// Rabindra Neupane
// Highlights the active chunk size pill and updates the KiB readout label.
function updateChunkSizeDisplay(chunkSizeBytes: number) {
    if (chunkSizeReadout) chunkSizeReadout.textContent = `Chunk: ${Math.round(chunkSizeBytes / 1024)} KiB`;
    chunkPills.forEach(chunkPill => {
        chunkPill.classList.toggle('is-active', Number(chunkPill.dataset.chunkSize) === chunkSizeBytes);
    });
}

// Rabindra Neupane
// Saves the selected fixed chunk size on the Go backend.
async function applyChunkSize(chunkSizeBytes: number) {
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
    if (!autoSyncCheckbox) return;
    const syncTarget = selectedDeviceID === '__all__' ? 'all' : (selectedDeviceAddress ?? '');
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
const syncNowButton = document.querySelector<HTMLButtonElement>('#sync-now-button');
const wholeFileButton = document.querySelector<HTMLButtonElement>('#send-whole-file-button');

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

    const fileNamesToTransfer = expandSelectedFileNames();
    if (fileNamesToTransfer.length === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'The selected folder has no files to sync yet.';
        return;
    }
    const activeActionButton = wholeFileMode ? wholeFileButton : syncNowButton;
    const buttonLabelElement = activeActionButton?.querySelector<HTMLElement>('.btn-label');
    const originalButtonLabel = buttonLabelElement?.textContent ?? activeActionButton?.textContent ?? '';
    const transferOutcomes: string[] = [];
    const technicalErrors: string[] = [];
    transferCancellationRequested = false;
    transferPaused = false;
    transferQueueEntries = destinationTargets.flatMap(targetPeer => fileNamesToTransfer.map(fileName => ({
        label: destinationTargets.length > 1 ? `${fileName} → ${targetPeer.name}` : fileName,
        state: 'Queued'
    })));
    renderTransferQueue();
    if (transferProgressPanel) transferProgressPanel.hidden = false;
    if (transferProgressTitle) transferProgressTitle.textContent = wholeFileMode ? 'Preparing whole-file transfer' : 'Preparing incremental sync';
    if (transferProgressDetail) transferProgressDetail.textContent = 'Waiting to start';
    if (transferProgressBar) transferProgressBar.style.width = '0%';
    if (transferProgressTrack) transferProgressTrack.setAttribute('aria-valuenow', '0');
    if (transferErrorDetails) transferErrorDetails.hidden = true;
    if (transferErrorText) transferErrorText.textContent = '';
    setTransferBusy(true);
    if (pauseTransferButton) pauseTransferButton.disabled = false;
    if (cancelTransferButton) cancelTransferButton.disabled = false;
    if (buttonLabelElement) buttonLabelElement.textContent = wholeFileMode ? 'Sending whole file...' : 'Syncing...';
    try {
        for (const targetPeer of destinationTargets) {
            const peerPrefix = destinationTargets.length > 1 ? `[${targetPeer.name}] ` : '';
            for (const [fileIndex, fileName] of fileNamesToTransfer.entries()) {
                const queueLabel = destinationTargets.length > 1 ? `${fileName} → ${targetPeer.name}` : fileName;
                if (transferCancellationRequested) {
                    setTransferQueueState(queueLabel, 'Cancelled');
                    continue;
                }
                setTransferQueueState(queueLabel, 'Sending');
                if (recentFileActivity) recentFileActivity.textContent = [...transferOutcomes, `${peerPrefix}${fileIndex + 1}/${fileNamesToTransfer.length}: ${wholeFileMode ? 'Sending' : 'Syncing'} ${fileName}...`].join('\n');
                try {
                    const syncResult = wholeFileMode ? await SendFile(targetPeer.address, fileName) : await SyncFile(targetPeer.address, fileName);
                    if (syncResult.keepLocal) {
                        transferOutcomes.push(`${peerPrefix}${fileName}: receiver kept its newer version. Use "Pull Selected from Peer" to fetch it.`);
                    } else if (syncResult.conflictFile) {
                        transferOutcomes.push(`${peerPrefix}Conflict for ${fileName}. Receiver kept its file; incoming copy: ${syncResult.conflictFile}`);
                    } else {
                        const resultSummary = wholeFileMode ? 'Whole file verified on receiver.'
                            : `Verified on receiver. Sent ${syncResult.chunksSent} of ${syncResult.totalChunks} chunks (${syncResult.chunkBytesSent} bytes of chunk data; excludes metadata and HTTP overhead).`;
                        transferOutcomes.push(`${peerPrefix}${fileName}: ${resultSummary}${syncResult.baseUpdated ? '' : ' Local file changed during transfer; latest edits are not confirmed synced.'}`);
                    }
                    setTransferQueueState(queueLabel, 'Complete');
                } catch (transferError) {
                    if (transferCancellationRequested) {
                        transferOutcomes.push(`${peerPrefix}${fileName}: transfer cancelled.`);
                        setTransferQueueState(queueLabel, 'Cancelled');
                    } else {
                        transferOutcomes.push(`${peerPrefix}Failed to ${wholeFileMode ? 'send' : 'sync'} ${fileName}: ${friendlyTransferError(transferError)}`);
                        technicalErrors.push(`${peerPrefix}${fileName}: ${String(transferError ?? 'Unknown transfer error')}`);
                        setTransferQueueState(queueLabel, 'Failed');
                    }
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
    if (!transferInProgress) return;
    const nextPausedState = !transferPaused;
    pauseTransferButton.disabled = true;
    try {
        await SetTransferPaused(nextPausedState);
        transferPaused = nextPausedState;
        pauseTransferButton.textContent = transferPaused ? 'Resume' : 'Pause';
        if (transferProgressDetail) transferProgressDetail.textContent = transferPaused ? 'Transfer paused. Resume when ready.' : 'Transfer resumed.';
    } catch (pauseError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot change transfer state: ${friendlyTransferError(pauseError)}`;
    } finally {
        pauseTransferButton.disabled = !transferInProgress;
    }
});

// Cancels the active backend request and prevents remaining queue items from starting.
cancelTransferButton?.addEventListener('click', async () => {
    if (!transferInProgress) return;
    transferCancellationRequested = true;
    cancelTransferButton.disabled = true;
    try {
        await CancelActiveTransfer();
        if (transferProgressTitle) transferProgressTitle.textContent = 'Cancelling transfer';
        if (transferProgressDetail) transferProgressDetail.textContent = 'Stopping the active request and remaining queued files.';
    } catch (cancelError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot cancel transfer: ${friendlyTransferError(cancelError)}`;
    }
});

pullFileButton?.addEventListener('click', async () => {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0 || !selectedDeviceAddress || selectedDeviceID === '__all__') {
        if (recentFileActivity) recentFileActivity.textContent = 'Select file(s) and one specific online peer to pull from.';
        return;
    }
    const filesToPull = expandSelectedFileNames();
    if (filesToPull.length === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'The selected folder has no files to pull.';
        return;
    }
    setTransferBusy(true);
    const pullOutcomes: string[] = [];
    try {
        for (const fileName of filesToPull) {
            try {
                const pullResult = await PullFile(selectedDeviceAddress, fileName);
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
    const filesToReconstruct = expandSelectedFileNames();
    if (filesToReconstruct.length === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'The selected folder has no files to reconstruct.';
        return;
    }
    setTransferBusy(true);
    const reconstructOutcomes: string[] = [];
    try {
        for (const fileName of filesToReconstruct) {
            try {
                await ReconstructFile(fileName);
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
const fileSearchInput = document.querySelector<HTMLInputElement>('#file-search-input');
const fileStatusFilterInput = document.querySelector<HTMLSelectElement>('#file-status-filter-input');
const fileDateFilterInput = document.querySelector<HTMLSelectElement>('#file-date-filter-input');
const fileTypeFilterInput = document.querySelector<HTMLSelectElement>('#file-type-filter-input');
const fileSizeFilterInput = document.querySelector<HTMLSelectElement>('#file-size-filter-input');
const customDateRange = document.querySelector<HTMLElement>('#custom-date-range');
const fileDateStartInput = document.querySelector<HTMLInputElement>('#file-date-start');
const fileDateEndInput = document.querySelector<HTMLInputElement>('#file-date-end');
const fileFilterMenu = document.querySelector<HTMLDetailsElement>('.file-filter-menu');
const fileFilterSummary = document.querySelector<HTMLElement>('#file-filter-summary span:last-child');
const refreshFilesButton = document.querySelector<HTMLButtonElement>('#refresh-files-button');
const refreshFilesLabel = document.querySelector<HTMLElement>('#refresh-files-label');
const fileDetailsPanel = document.querySelector<HTMLElement>('.file-details');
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

function applySelectionState(entryName: string, isChecked: boolean) {
    if (!entryName) return;
    if (isChecked) selectedFileNames.add(entryName);
    else selectedFileNames.delete(entryName);
    selectionSource = 'Synced Files';
    updateFileSelection();
}

function endLeftDragSelection() {
    if (!leftDragSelecting) return;
    if (leftDragActivated) suppressNextRowClick = true;
    leftDragSelecting = false;
    leftDragAnchorName = null;
    leftDragActivated = false;
    document.getElementById('synced-file-list')?.classList.remove('is-left-selecting');
}

window.addEventListener('mousemove', mouseEvent => {
    if (!leftDragSelecting) return;
    const hoveredElement = document.elementFromPoint(mouseEvent.clientX, mouseEvent.clientY);
    const hoveredRow = hoveredElement?.closest<HTMLTableRowElement>('#synced-file-list tr[data-entry-name]');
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
    const target = clickEvent.target as HTMLElement | null;
    if (!target) return;
    if (target.closest('#synced-file-list tr, #sync-destination-section, .header-actions, .file-table-tools, .folder-breadcrumbs, .file-actions-menu, button, input, select, label, summary, a, [role="menu"], [role="listbox"]')) {
        return;
    }
    selectedFileNames.clear();
    updateFileSelection();
});

function canDropOntoFolder(paths: string[], targetFolder: string): boolean {
    return paths.some(sourcePath =>
        sourcePath
        && sourcePath !== targetFolder
        && parentFolderOf(sourcePath) !== targetFolder
        && !targetFolder.startsWith(`${sourcePath}/`),
    );
}

function parentFolderOf(relPath: string): string {
    const slashIndex = relPath.lastIndexOf('/');
    return slashIndex > 0 ? relPath.slice(0, slashIndex) : '';
}

function baseNameOf(relPath: string): string {
    const slashIndex = relPath.lastIndexOf('/');
    return slashIndex >= 0 ? relPath.slice(slashIndex + 1) : relPath;
}

// Expands any selected folders into all regular files inside them for peer transfers.
function expandSelectedFileNames(): string[] {
    const expanded = new Set<string>();
    const dirSet = new Set(allSyncedEntries.filter(entry => entry.isDir).map(entry => entry.name));
    for (const selectedName of selectedFileNames) {
        if (dirSet.has(selectedName)) {
            const prefix = `${selectedName}/`;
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

async function moveEntriesIntoFolder(sourceRelPaths: string[], targetFolderRelPath: string) {
    const movablePaths = sourceRelPaths.filter(sourcePath =>
        sourcePath
        && sourcePath !== targetFolderRelPath
        && parentFolderOf(sourcePath) !== targetFolderRelPath
        && !targetFolderRelPath.startsWith(`${sourcePath}/`),
    );
    if (movablePaths.length === 0) return;

    let movedCount = 0;
    const moveErrors: string[] = [];
    for (const sourceRelPath of movablePaths) {
        try {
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

function renderFolderBreadcrumbs() {
    const breadcrumbNav = document.getElementById('folder-breadcrumbs');
    if (!breadcrumbNav) return;
    breadcrumbNav.replaceChildren();

    const segments: { label: string; path: string }[] = [{ label: 'Synced Files', path: '' }];
    if (currentFolderPath) {
        let runningPath = '';
        for (const part of currentFolderPath.split('/')) {
            runningPath = runningPath ? `${runningPath}/${part}` : part;
            segments.push({ label: part, path: runningPath });
        }
    }

    segments.forEach((segment, index) => {
        if (index > 0) {
            const separator = document.createElement('span');
            separator.className = 'breadcrumb-separator';
            separator.appendChild(createLucideIcon(ChevronRight, { size: 13 }));
            breadcrumbNav.appendChild(separator);
        }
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
            const fallbackPath = dragEvent.dataTransfer?.getData('text/plain') || '';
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
    const scrollViewport = document.querySelector<HTMLElement>('.file-table-scroll');
    const filesTableElement = document.querySelector<HTMLTableElement>('.file-table');
    if (!scrollViewport || !filesTableElement) return;
    const tableRows = filesTableElement.tBodies[0]?.rows;
    if (!tableRows?.length) {
        scrollViewport.style.maxHeight = '';
        return;
    }
    const lastVisibleRow = tableRows[Math.min(6, tableRows.length) - 1];
    const visibleHeight = lastVisibleRow.getBoundingClientRect().bottom - filesTableElement.getBoundingClientRect().top;
    scrollViewport.style.maxHeight = `${Math.ceil(visibleHeight)}px`;
}

const fileTableObserver = new ResizeObserver(sizeFileList);
const fileTable = document.querySelector('.file-table');
if (fileTable) fileTableObserver.observe(fileTable);
window.addEventListener('beforeunload', () => fileTableObserver.disconnect());

// Rabindra Neupane
// Synchronizes row checkboxes, the select-all checkbox, and selection counters.
function updateFileSelection() {
    const selectionSummaryLabel = document.getElementById('selected-files');
    if (selectionSummaryLabel) selectionSummaryLabel.textContent = selectedFileNames.size
        ? `${selectionSource} (${selectedFileNames.size} selected): ${[...selectedFileNames].join(', ')}`
        : 'No files selected';
    document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]').forEach(checkboxInput => {
        checkboxInput.checked = selectedFileNames.has(checkboxInput.value);
        const row = checkboxInput.closest('tr');
        row?.classList.toggle('selected-file', checkboxInput.checked);
        const nameCell = row?.querySelector<HTMLElement>('.file-name-cell');
        if (nameCell) nameCell.draggable = checkboxInput.checked;
    });
    const selectedCountPill = document.getElementById('selected-file-count');
    if (selectedCountPill) selectedCountPill.textContent = `${selectedFileNames.size} file${selectedFileNames.size === 1 ? '' : 's'} selected`;
    const rowCheckboxes = Array.from(document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]'));
    const selectAllCheckbox = document.querySelector<HTMLInputElement>('#select-all-files');
    if (selectAllCheckbox) {
        selectAllCheckbox.checked = rowCheckboxes.length > 0 && rowCheckboxes.every(checkboxInput => checkboxInput.checked);
        selectAllCheckbox.indeterminate = selectedFileNames.size > 0 && !selectAllCheckbox.checked;
    }
    updateTransferActionAvailability();
}

// Rabindra Neupane
// Formats a byte count into B, KB, or MB for the file table.
function formatFileSize(sizeBytes: number): string {
    if (sizeBytes < 1024) return `${sizeBytes} B`;
    if (sizeBytes < 1024 * 1024) return `${(sizeBytes / 1024).toFixed(sizeBytes < 10 * 1024 ? 1 : 0)} KB`;
    return `${(sizeBytes / (1024 * 1024)).toFixed(1)} MB`;
}

// Rabindra Neupane
// Converts a timestamp string to local date/time when valid.
function formatModifiedTime(timestampValue: string): string {
    const modifiedDate = new Date(timestampValue);
    return Number.isNaN(modifiedDate.getTime()) ? timestampValue : modifiedDate.toLocaleString();
}

// matchesModifiedDate applies the selected local-time date range to one file timestamp.
function matchesModifiedDate(timestampValue: string): boolean {
    // Keep every file visible when no date range is selected.
    if (fileDateFilter === 'all') return true;
    // Exclude an invalid timestamp only when a date filter requires a valid date.
    const modifiedDate = new Date(timestampValue);
    if (Number.isNaN(modifiedDate.getTime())) return false;
    // Compare inclusive local start and end dates when the user selects a custom range.
    if (fileDateFilter === 'custom') {
        const startDate = fileDateStartInput?.value ? new Date(`${fileDateStartInput.value}T00:00:00`) : null;
        const endDate = fileDateEndInput?.value ? new Date(`${fileDateEndInput.value}T23:59:59.999`) : null;
        return (!startDate || modifiedDate >= startDate) && (!endDate || modifiedDate <= endDate);
    }
    // Compare against the start of today in the current device time zone.
    const now = new Date();
    const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    if (fileDateFilter === 'today') return modifiedDate >= startOfToday;
    // Use rolling local-time windows for the week and month options.
    const daysToSubtract = fileDateFilter === 'week' ? 7 : 30;
    const rangeStart = new Date(startOfToday);
    rangeStart.setDate(rangeStart.getDate() - daysToSubtract);
    return modifiedDate >= rangeStart;
}

// fileCategory groups common extensions without asking the backend to infer a file's contents.
function fileCategory(fileName: string): string {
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
    const tenMegabytes = 10 * 1024 * 1024;
    const hundredMegabytes = 100 * 1024 * 1024;
    if (fileSizeFilter === 'small') return sizeBytes < tenMegabytes;
    if (fileSizeFilter === 'medium') return sizeBytes >= tenMegabytes && sizeBytes <= hundredMegabytes;
    if (fileSizeFilter === 'large') return sizeBytes > hundredMegabytes;
    return true;
}

// updateFileFilterSummary shows when one or more optional filters are narrowing the list.
function updateFileFilterSummary() {
    const activeCount = [fileStatusFilter, fileTypeFilter, fileSizeFilter, fileDateFilter !== 'all' ? fileDateFilter : ''].filter(Boolean).length;
    if (fileFilterSummary) {
        fileFilterSummary.textContent = activeCount ? `Filters (${activeCount})` : 'Filters';
    }
    const clearFiltersButton = document.getElementById('clear-filters-button') as HTMLButtonElement | null;
    if (clearFiltersButton) {
        clearFiltersButton.disabled = activeCount === 0;
    }
}

// renderFileStatusFilter keeps all core FileSync statuses plus any backend-reported statuses available.
function renderFileStatusFilter(fileStatuses: Record<string, string>) {
    if (!fileStatusFilterInput) return;
    const knownStatuses = ['Local only', 'Modified', 'Synced', 'Conflict'];
    const availableStatuses = [...new Set([...knownStatuses, ...Object.values(fileStatuses).filter(Boolean)])]
        .sort((firstStatus, secondStatus) => firstStatus.localeCompare(secondStatus));
    if (fileStatusFilter && !availableStatuses.includes(fileStatusFilter)) fileStatusFilter = '';
    fileStatusFilterInput.replaceChildren(new Option('All statuses', ''));
    for (const status of availableStatuses) fileStatusFilterInput.appendChild(new Option(status, status));
    fileStatusFilterInput.value = fileStatusFilter;
}

let activeFileActionsMenu: HTMLDivElement | null = null;
let activeFileActionsButton: HTMLButtonElement | null = null;

// closeFileActionsMenu removes the currently open per-file overflow menu.
function closeFileActionsMenu() {
    activeFileActionsMenu?.remove();
    if (activeFileActionsButton) activeFileActionsButton.setAttribute('aria-expanded', 'false');
    activeFileActionsMenu = null;
    activeFileActionsButton = null;
}

// selectSingleFile makes an overflow action operate on exactly the chosen table row.
function selectSingleFile(fileName: string) {
    selectedFileNames.clear();
    selectedFileNames.add(fileName);
    selectionSource = 'File actions';
    updateFileSelection();
}

// pullSingleFile fetches the selected file from the one currently selected peer.
async function pullSingleFile(fileName: string) {
    if (!selectedDeviceAddress || selectedDeviceID === '__all__') {
        if (recentFileActivity) recentFileActivity.textContent = 'Choose one online device before fetching a file.';
        return;
    }
    setTransferBusy(true);
    try {
        const pullResult = await PullFile(selectedDeviceAddress, fileName);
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
        await ReconstructFile(fileName);
        if (recentFileActivity) recentFileActivity.textContent = `${fileName}: reconstructed and SHA-256 verified in Reconstructed Files.`;
    } catch (reconstructionError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not verify ${fileName}: ${reconstructionError}`;
    } finally {
        setTransferBusy(false);
    }
}

// archiveSingleFile keeps a protected archive copy before removing the workspace file.
async function archiveSingleFile(fileName: string) {
    if (!window.confirm(`Archive ${fileName}? The file will leave Synced Files but remain restorable from Archive.`)) return;
    try {
        await ArchiveSyncedFile(fileName);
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
        const savedPath = await SaveSyncedFileToComputer(fileName);
        if (recentFileActivity) recentFileActivity.textContent = savedPath
            ? `${fileName}: saved to ${savedPath}.`
            : `${fileName}: save canceled.`;
    } catch (saveError) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not save ${fileName}: ${saveError}`;
    }
}

// createFileActionButton builds one compact menu item with an optional unavailable hint.
function createFileActionButton(label: string, disabled: boolean, hint: string, action: () => void) {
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
    if (!window.confirm(`Move "${folderName}" and everything inside it to Archive? You can restore the folder from Archive.`)) return;
    try {
        await DeleteSyncedFolder(folderName);
        selectedFileNames.delete(folderName);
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

// openFileActionsMenu displays single-file or folder actions without clipping inside the table.
function openFileActionsMenu(actionButton: HTMLButtonElement, fileName: string, isFolder = false) {
    if (activeFileActionsButton === actionButton) {
        closeFileActionsMenu();
        return;
    }
    closeFileActionsMenu();
    const hasSpecificPeer = Boolean(selectedDeviceAddress) && selectedDeviceID !== '__all__';
    const canSync = !transferInProgress && localRegistrationIsReady && Boolean(selectedDeviceAddress);
    const canFetch = !transferInProgress && localRegistrationIsReady && hasSpecificPeer;
    const menu = document.createElement('div');
    menu.className = 'file-actions-menu';
    menu.setAttribute('role', 'menu');
    menu.setAttribute('aria-label', `Actions for ${fileName}`);
    if (isFolder) {
        menu.append(
            createFileActionButton('Open folder', false, '', () => {
                currentFolderPath = fileName;
                fileListSignature = '';
                void refreshSyncedFiles();
            }),
            createFileActionButton('Sync folder now', !canSync, 'Choose an online destination to sync this folder.', () => {
                selectSingleFile(fileName);
                void transferSelectedFiles(false);
            }),
            createFileActionButton('Open Synced Files folder', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFilesFolder().catch(folderError => {
                    if (recentFileActivity) recentFileActivity.textContent = `Could not open Synced Files: ${folderError}`;
                });
            }),
            createFileActionButton('Download as ZIP', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void saveSingleFileToComputer(fileName);
            }),
            createFileActionButton('Delete folder', transferInProgress, 'Wait for the current transfer to finish.', () => {
                void deleteSingleFolder(fileName);
            }),
        );
    } else {
        menu.append(
            createFileActionButton('Sync now', !canSync, 'Choose an online destination to sync this file.', () => {
                selectSingleFile(fileName);
                void transferSelectedFiles(false);
            }),
            createFileActionButton('Fetch latest from peer', !canFetch, 'Choose one specific online device to fetch this file.', () => {
                selectSingleFile(fileName);
                void pullSingleFile(fileName);
            }),
            createFileActionButton('Reconstruct and verify', transferInProgress, 'Wait for the current transfer to finish.', () => {
                selectSingleFile(fileName);
                void reconstructSingleFile(fileName);
            }),
            createFileActionButton('Open Synced Files folder', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void OpenSyncedFilesFolder().catch(folderError => {
                    if (recentFileActivity) recentFileActivity.textContent = `Could not open Synced Files: ${folderError}`;
                });
            }),
            createFileActionButton('Save to computer', !hasWailsGo(), 'Available when running FileSync.exe or wails dev.', () => {
                void saveSingleFileToComputer(fileName);
            }),
            createFileActionButton('Delete from workspace (archive first)', transferInProgress, 'Wait for the current transfer to finish.', () => {
                void archiveSingleFile(fileName);
            }),
        );
    }
    document.body.appendChild(menu);
    const buttonBounds = actionButton.getBoundingClientRect();
    const menuBounds = menu.getBoundingClientRect();
    menu.style.left = `${Math.max(8, Math.min(buttonBounds.right - menuBounds.width, window.innerWidth - menuBounds.width - 8))}px`;
    menu.style.top = `${Math.max(8, Math.min(buttonBounds.bottom + 6, window.innerHeight - menuBounds.height - 8))}px`;
    actionButton.setAttribute('aria-expanded', 'true');
    activeFileActionsMenu = menu;
    activeFileActionsButton = actionButton;
    menu.querySelector<HTMLButtonElement>('.file-actions-item:not(:disabled)')?.focus();
}

// Close the overflow menu when focus moves outside its button and surface.
document.addEventListener('pointerdown', pointerEvent => {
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
    const fileListStatus = document.getElementById('file-list-status');
    try {
        const [syncedFiles, fileStatuses] = await Promise.all([
            ListSyncedFiles(),
            GetFileSyncStatuses().catch(() => ({} as Record<string, string>))
        ]);
        allSyncedEntries = syncedFiles;
        if (currentFolderPath && !syncedFiles.some(entry => entry.isDir && entry.name === currentFolderPath)) {
            currentFolderPath = '';
        }
        renderFolderBreadcrumbs();

        for (const fileName of selectedFileNames) {
            if (!syncedFiles.some(syncedFile => syncedFile.name === fileName)) selectedFileNames.delete(fileName);
        }
        updateFileSelection();
        // Keep the status choices current before filtering the visible file rows.
        renderFileStatusFilter(fileStatuses);

        const hasActiveFilter = Boolean(fileSearchTerm || fileStatusFilter || fileDateFilter !== 'all' || fileTypeFilter || fileSizeFilter);
        const filteredSyncedFiles = syncedFiles.filter(syncedFile => {
            if (!hasActiveFilter && parentFolderOf(syncedFile.name) !== currentFolderPath) {
                return false;
            }
            const syncStatus = fileStatuses[syncedFile.name] || 'Local only';
            const entryType = syncedFile.isDir ? 'folder' : fileCategory(syncedFile.name);
            return syncedFile.name.toLocaleLowerCase().includes(fileSearchTerm)
                && (!fileStatusFilter || syncStatus === fileStatusFilter)
                && matchesModifiedDate(syncedFile.modified)
                && (!fileTypeFilter || entryType === fileTypeFilter)
                && matchesFileSize(syncedFile.size);
        });
        const tableSignature = JSON.stringify({ syncedFiles, fileStatuses, currentFolderPath, fileSearchTerm, fileStatusFilter, fileDateFilter, fileTypeFilter, fileSizeFilter, customDateStart: fileDateStartInput?.value, customDateEnd: fileDateEndInput?.value });
        if (tableSignature !== fileListSignature) {
            const fileTableBody = document.getElementById('synced-file-list');
            if (!fileTableBody) return;
            closeFileActionsMenu();
            fileTableBody.replaceChildren();
            for (const syncedFile of filteredSyncedFiles) {
                const isFolder = Boolean(syncedFile.isDir);
                const fileRow = document.createElement('tr');
                fileRow.dataset.entryName = syncedFile.name;
                if (isFolder) {
                    fileRow.classList.add('is-folder-row');
                    fileRow.dataset.folderPath = syncedFile.name;
                }

                if (isFolder) {
                    fileRow.addEventListener('dragover', dragEvent => {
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
                        const fallbackPath = dragEvent.dataTransfer?.getData('text/plain') || '';
                        const pathsToMove = draggedEntryPaths.length > 0 ? [...draggedEntryPaths] : (fallbackPath ? [fallbackPath] : []);
                        draggedEntryPaths = [];
                        if (pathsToMove.length > 0) void moveEntriesIntoFolder(pathsToMove, syncedFile.name);
                    });
                }

                const checkboxCell = document.createElement('td');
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

                const fileCheckbox = document.createElement('input');
                fileCheckbox.type = 'checkbox';
                fileCheckbox.name = 'sync-file';
                fileCheckbox.value = syncedFile.name;
                fileCheckbox.checked = selectedFileNames.has(syncedFile.name);
                fileRow.classList.toggle('selected-file', fileCheckbox.checked);
                const toggleSelection = (isChecked: boolean) => {
                    if (isChecked) selectedFileNames.add(syncedFile.name);
                    else selectedFileNames.delete(syncedFile.name);
                    selectionSource = 'Synced Files';
                    updateFileSelection();
                };
                fileRow.addEventListener('mousedown', mouseEvent => {
                    if (mouseEvent.button !== 0) return;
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

                const displayLabel = hasActiveFilter ? syncedFile.name : baseNameOf(syncedFile.name);
                if (isFolder) {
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
                    nameCell.addEventListener('click', () => {
                        if (suppressNextRowClick) {
                            suppressNextRowClick = false;
                            return;
                        }
                        toggleSelection(!selectedFileNames.has(syncedFile.name));
                    });
                }

                checkboxCell.appendChild(fileCheckbox);
                fileRow.appendChild(checkboxCell);
                fileRow.appendChild(nameCell);

                const syncStatus = fileStatuses[syncedFile.name] || 'Local only';
                const sizeText = formatFileSize(syncedFile.size);
                for (const [columnIndex, cellText] of [syncStatus, sizeText, formatModifiedTime(syncedFile.modified)].entries()) {
                    const tableCell = document.createElement('td');
                    if (columnIndex === 0) {
                        const statusBadge = document.createElement('span');
                        statusBadge.className = `status-pill file-status-${syncStatus.toLowerCase().replace(/\s+/g, '-')}`;
                        statusBadge.textContent = cellText;
                        tableCell.appendChild(statusBadge);
                    } else {
                        tableCell.textContent = cellText;
                    }
                    fileRow.appendChild(tableCell);
                }
                // Add a compact overflow trigger for file or folder actions.
                const actionsCell = document.createElement('td');
                actionsCell.className = 'file-actions-cell';
                const actionsButton = document.createElement('button');
                actionsButton.type = 'button';
                actionsButton.className = 'file-actions-trigger';
                actionsButton.setAttribute('aria-label', `Actions for ${syncedFile.name}`);
                actionsButton.setAttribute('aria-haspopup', 'menu');
                actionsButton.setAttribute('aria-expanded', 'false');
                actionsButton.appendChild(createLucideIcon(MoreHorizontal, { size: 16 }));
                actionsButton.addEventListener('click', clickEvent => {
                    // Prevent the table selection handler from changing the selected items.
                    clickEvent.stopPropagation();
                    openFileActionsMenu(actionsButton, syncedFile.name, isFolder);
                });
                actionsCell.appendChild(actionsButton);
                fileRow.appendChild(actionsCell);
                fileTableBody.appendChild(fileRow);
            }
            // Explain an empty filtered result without treating the workspace itself as empty.
            if (filteredSyncedFiles.length === 0 && (syncedFiles.length > 0 || currentFolderPath !== '')) {
                const noMatchesRow = document.createElement('tr');
                const noMatchesCell = document.createElement('td');
                noMatchesCell.colSpan = 6;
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
        const tableScroll = document.getElementById('file-table-scroll');
        const emptyState = document.getElementById('file-empty-state');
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

const filterDropdownSyncCallbacks: (() => void)[] = [];

function syncAllFilterDropdowns() {
    for (const syncCallback of filterDropdownSyncCallbacks) syncCallback();
}

function closeAllFilterDropdowns(exceptWrapper?: HTMLElement) {
    document.querySelectorAll<HTMLElement>('.filter-dropdown.is-open').forEach(dropdown => {
        if (dropdown !== exceptWrapper) dropdown.classList.remove('is-open');
    });
}

// Replaces native OS select popups with compact dark dropdowns capped at 3 visible options with scroll.
function setupFilterDropdown(selectElement: HTMLSelectElement | null) {
    if (!selectElement || !selectElement.parentElement) return;
    const wrapper = document.createElement('div');
    wrapper.className = 'filter-dropdown';

    const trigger = document.createElement('button');
    trigger.type = 'button';
    trigger.className = 'filter-dropdown-trigger';
    trigger.setAttribute('aria-haspopup', 'listbox');
    trigger.setAttribute('aria-expanded', 'false');

    const triggerLabel = document.createElement('span');
    triggerLabel.className = 'filter-dropdown-label';
    const triggerChevron = createLucideIcon(ChevronDown, { size: 14 });
    trigger.append(triggerLabel, triggerChevron);

    const menu = document.createElement('div');
    menu.className = 'filter-dropdown-menu';
    menu.setAttribute('role', 'listbox');

    const renderOptions = () => {
        const selectedOption = selectElement.selectedOptions[0] ?? selectElement.options[0];
        triggerLabel.textContent = selectedOption?.textContent ?? '';
        menu.replaceChildren();
        for (const option of Array.from(selectElement.options)) {
            const optionButton = document.createElement('button');
            optionButton.type = 'button';
            optionButton.className = 'filter-dropdown-option';
            optionButton.setAttribute('role', 'option');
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

    const optionObserver = new MutationObserver(renderOptions);
    optionObserver.observe(selectElement, { childList: true });
    selectElement.addEventListener('change', renderOptions);
    filterDropdownSyncCallbacks.push(renderOptions);
    renderOptions();
}

for (const selectElement of [fileStatusFilterInput, fileTypeFilterInput, fileDateFilterInput, fileSizeFilterInput]) {
    setupFilterDropdown(selectElement);
}

document.addEventListener('pointerdown', pointerEvent => {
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
    const refreshStartedAt = performance.now();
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
    const buttonLabelSpan = clickedButton.querySelector('span:last-child');
    const originalButtonLabel = buttonLabelSpan?.textContent ?? 'Add Files';
    clickedButton.disabled = true;
    if (buttonLabelSpan) buttonLabelSpan.textContent = 'Adding...';
    try {
        const addResult = await AddFiles();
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

// Imports files or folders dropped on the Synced Files table (or onto a specific folder row).
async function addDroppedFilesToWorkspace(filePaths: string[], targetFolder = currentFolderPath) {
    if (filePaths.length === 0) return;
    try {
        const addResult = await AddDroppedFilesToFolder(filePaths, targetFolder);
        await refreshSyncedFiles();
        if (addResult.names.length) {
            selectedFileNames.clear();
            addResult.names.forEach(fileName => selectedFileNames.add(fileName));
            selectionSource = 'Dropped items — Synced Files';
            updateFileSelection();
            if (recentFileActivity) recentFileActivity.textContent = `${addResult.names.length} item${addResult.names.length === 1 ? '' : 's'} added to ${targetFolder || 'Synced Files'}.`;
        }
        if (addResult.errors.length && recentFileActivity) recentFileActivity.textContent = addResult.errors.join('\n');
    } catch (dropError) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot add dropped item: ${friendlyTransferError(dropError)}`;
    }
}

document.getElementById('new-folder-button')?.addEventListener('click', async () => {
    const folderName = window.prompt('Enter a name for the new folder:');
    if (!folderName || !folderName.trim()) return;
    const cleanName = folderName.trim().replace(/[\\/]+/g, '');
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
    const addFolderBtn = document.getElementById('add-folder-button') as HTMLButtonElement | null;
    const labelSpan = addFolderBtn?.querySelector('span:last-child');
    const originalLabel = labelSpan?.textContent ?? 'Add Folder';
    if (addFolderBtn) addFolderBtn.disabled = true;
    if (labelSpan) labelSpan.textContent = 'Adding...';
    try {
        const addResult = await AddFolder();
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
const fileListTimer = window.setInterval(() => { void refreshSyncedFiles(); }, 2000);
window.addEventListener('beforeunload', () => window.clearInterval(fileListTimer));

///// Nisham Karki
let recentActivites: string[] = [];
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
    const activityObserver = new MutationObserver(() => {
        const text = recentFileActivity.textContent?.trim() ?? '';
        if (!text || text === 'No recent activity') return;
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
    const errorObserver = new MutationObserver(() => {
        const text = transferErrorText.textContent?.trim() ?? '';
        if (!text) return;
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
        const dropElement = document.elementFromPoint(dropX, dropY);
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
    EventsOn('system-log', (logEvent: BackendSystemLogEvent) => {
        const level: SystemLogLevel = ['info', 'warn', 'error'].includes(logEvent.level)
            ? logEvent.level
            : 'info';
        const source = logEvent.source?.trim();
        const message = logEvent.message?.trim();
        if (!message) return;
        appendSystemLog(level, source ? `[${source}] ${message}` : message);
    });

    // Show backend chunk telemetry while a file transfer is running.
    EventsOn('transfer-progress', (progress: TransferProgressEvent) => {
        renderTransferProgress(progress);
        if (progress.phase === 'complete' || progress.phase === 'failed') {
            const label = `${progress.fileName} (${progress.chunksSent}/${progress.totalChunks} chunks)`;
            appendActivityFeedEntry(progress.phase === 'complete' ? 'Transfer' : 'Transfer Error', label);
            if (progress.phase === 'failed') {
                appendSystemLog('error', `Transfer failed: ${label}`);
            }
        }
    });

    EventsOn('file-change', (modifiedFile: string) => {
        void refreshSyncedFiles();
        addRecentActivity(modifiedFile);
        appendActivityFeedEntry('Watcher', modifiedFile);
        appendSystemLog('info', `File watcher event: ${modifiedFile}`);
    });

    EventsOn('auto-sync-result', (autoSyncMessage: string) => {
        void refreshSyncedFiles();
        addRecentActivity(autoSyncMessage);
        appendActivityFeedEntry('Auto-Sync', autoSyncMessage);
        appendSystemLog('info', autoSyncMessage);
    });

    EventsOn('conflict-detected', (fileName: string) => {
        appendActivityFeedEntry('Conflict', `Conflict detected for ${fileName}`);
        appendSystemLog('warn', `Synchronization conflict detected for ${fileName}`);
    });

    EventsOn('settings-updated', () => {
        void refreshWorkspaceControlsFromSettings();
        void refreshSyncedFiles();
        appendSystemLog('info', 'Workspace settings updated');
    });
}

window.addEventListener('filesync:settings-updated', () => {
    void refreshWorkspaceControlsFromSettings();
});

// Rabindra Neupane
void refreshRegistration();
const registrationRefreshTimer = window.setInterval(() => { void refreshRegistration(); }, 5000);
const pairingCountdownTimer = window.setInterval(renderPairingCountdown, 1000);
const pairingLockoutTimer = window.setInterval(renderPairingLockout, 1000);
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
