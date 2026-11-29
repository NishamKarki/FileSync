// Author: Rabindra Neupane
// Main FileSync window: file table, peers, live activity, and sync dock.
// Nisham, Rabindra and Santosh all have parts in here, marked by name below.

// Go functions from app.go that Wails makes available to the frontend
import {
    AddFiles,
    ListSyncedFiles,
    DiscoverDevices,
    SendFile,
    SyncFile,
    PullFile,
    ReconstructFile,
    GetChunkSize,
    GetDesktopPreferences,
    SetChunkSize,
    GetAutoSync,
    SetAutoSync,
    GetFileSyncStatuses,
    GetFileIntegrityDetails,
    GetTransferHistory,
    GetPeerChunkAvailability,
    RecoverMissingChunksFromPeers,
    SimulateMissingLocalChunks,
    RunGuidedBenchmark,
    ExportBenchmarkReport,
    TestPeerConnection,
    ConfigureCoordinator,
    GetRegistrationStatus,
    GetRegisteredDevices,
    StartCoordinatorPairing,
    GetCoordinatorPairingStatus,
    RemoveRegisteredDevice
} from '../wailsjs/go/main/App';

// EventsOn listens for events sent from Go, like the file changes from fileWatcher.go
import { EventsOn, InitializeNotifications, IsNotificationAvailable, SendNotification } from '../wailsjs/runtime/runtime';

import './main-window.css';

import {
    Activity,
    AlertTriangle,
    Archive,
    ArrowLeftRight,
    CheckCircle2,
    ChevronDown,
    Download,
    File as FileIcon,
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
            <section class="local-node-card" aria-label="Local FileSync node">
                <span class="local-node-label">LOCAL NODE</span>
                <strong id="sidebar-device-name">Loading device...</strong>
                <span id="sidebar-device-address">Checking connection...</span>
                <span id="sidebar-role" class="role-badge">Client</span>
            </section>
        </aside>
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
                        <button id="select-file-button" class="btn-primary" type="button">
                            <span id="add-files-icon" class="icon-slot-16"></span>
                            <span>Add Files</span>
                        </button>
                    </div>
                </section>
                <section class="file-details">
                    <div class="file-table-bar">
                        <p id="file-list-status" role="status"></p>
                        <span id="chunk-size-readout" class="chunk-size-readout">Chunk: 4 KiB</span>
                    </div>
                    <div id="file-table-scroll" class="file-table-scroll" tabindex="0" role="region" aria-label="Files in Synced Files, scroll to view more">
                        <table class="file-table">
                            <thead>
                                <tr>
                                    <th><input id="select-all-files" type="checkbox" aria-label="Select all files"></th>
                                    <th>Name</th>
                                    <th>Status</th>
                                    <th>Size</th>
                                    <th>Modified</th>
                                    <th><span class="visually-hidden">Details</span></th>
                                </tr>
                            </thead>
                            <tbody id="synced-file-list"></tbody>
                        </table>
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
                <aside id="file-integrity-inspector" class="file-integrity-inspector" hidden>
                    <div class="integrity-inspector-heading"><h2 id="integrity-file-name">File integrity details</h2><button id="close-integrity-inspector" type="button" aria-label="Close file integrity details">×</button></div>
                    <dl id="integrity-details-list" class="integrity-details-list"></dl>
                    <div class="integrity-actions">
                        <button id="check-peer-chunks-button" class="btn-secondary" type="button">Show peer chunk availability</button>
                        <button id="recover-peer-chunks-button" class="btn-secondary" type="button">Recover missing chunks</button>
                        <button id="simulate-missing-chunk-button" class="btn-secondary" type="button">Demo: remove one cached chunk</button>
                    </div>
                    <p id="integrity-action-status" class="integrity-action-status" role="status"></p>
                </aside>
                <section id="sync-destination-section" class="sync-destination-section">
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
                                <button id="open-benchmark-button" class="diagnostics-action" type="button">Open Benchmark Lab</button>
                            </div>
                        </details>
                    </div>
                </section>
                <details class="activity-card" open>
                    <summary class="activity-summary">
                        <span class="activity-title-group">
                            <span id="activity-icon" class="icon-slot-16"></span>
                            <span>Live Activity</span>
                        </span>
                        <span class="activity-pulse">Live</span>
                    </summary>
                    <div class="activity-body">
                        <section id="transfer-progress-strip" class="transfer-progress-strip" hidden aria-live="polite">
                            <div class="transfer-progress-heading"><strong id="transfer-progress-title">Preparing transfer</strong><span id="transfer-progress-percent">0%</span></div>
                            <div class="transfer-progress-track"><span id="transfer-progress-fill"></span></div>
                            <p id="transfer-progress-meta"></p>
                            <p id="transfer-resume-banner" class="transfer-resume-banner" hidden></p>
                        </section>
                        <div id="recent-activity">No recent activity</div>
                        <details id="transfer-error-details" hidden>
                            <summary>Technical details</summary>
                            <pre id="transfer-error-text"></pre>
                        </details>
                    </div>
                </details>
            </main>
            <dialog id="benchmark-dialog" class="benchmark-dialog" aria-labelledby="benchmark-dialog-title">
                <form method="dialog" class="benchmark-dialog-shell">
                    <div class="benchmark-dialog-heading"><div><h2 id="benchmark-dialog-title">Benchmark Lab</h2><p>Compare a controlled incremental edit with a whole-file transfer.</p></div><button id="close-benchmark-button" type="submit" aria-label="Close Benchmark Lab">×</button></div>
                    <div class="benchmark-controls">
                        <label>File size<select id="benchmark-size"><option value="131072">128 KB</option><option value="4194304">4 MB</option><option value="33554432">32 MB</option></select></label>
                        <label>Chunk size<select id="benchmark-chunk-size"><option value="4096">4 KB</option><option value="16384" selected>16 KB</option><option value="65536">64 KB</option><option value="262144">256 KB</option></select></label>
                        <label>Edit location<select id="benchmark-edit-location"><option value="beginning">Beginning</option><option value="middle" selected>Middle</option><option value="end">End</option></select></label>
                    </div>
                    <div class="benchmark-actions"><button id="run-benchmark-button" class="btn-primary" type="button">Run comparison</button><button id="export-benchmark-button" class="btn-secondary" type="button">Export report</button></div>
                    <div id="benchmark-result" class="benchmark-result" role="status">Choose an online destination, then run a controlled comparison.</div>
                </form>
            </dialog>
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

// Rabindra Neupane
// Switches between the Sync Workspace and Connections panels and updates tab accessibility state.
function showDashboardTab(selectedTab: 'sync' | 'connections') {
    const syncTabButton = document.querySelector<HTMLButtonElement>('#sync-dashboard-tab');
    const connectionsTabButton = document.querySelector<HTMLButtonElement>('#connections-tab');
    const syncPanel = document.getElementById('sync-dashboard-panel');
    const connectionsPanel = document.getElementById('connections-panel');
    if (!syncTabButton || !connectionsTabButton || !syncPanel || !connectionsPanel) return;

    const showingSyncWorkspace = selectedTab === 'sync';
    syncPanel.hidden = !showingSyncWorkspace;
    connectionsPanel.hidden = showingSyncWorkspace;
    syncTabButton.classList.toggle('active-tab', showingSyncWorkspace);
    connectionsTabButton.classList.toggle('active-tab', !showingSyncWorkspace);
    syncTabButton.setAttribute('aria-selected', String(showingSyncWorkspace));
    connectionsTabButton.setAttribute('aria-selected', String(!showingSyncWorkspace));
    const workspaceTitleElement = document.getElementById('workspace-title');
    if (workspaceTitleElement) workspaceTitleElement.textContent = showingSyncWorkspace ? 'FileSync Workspace' : 'Connections & Peers';
    const workspaceSubtitleElement = document.getElementById('workspace-subtitle');
    if (workspaceSubtitleElement) workspaceSubtitleElement.textContent = showingSyncWorkspace
        ? 'Synced Files'
        : 'Device registration and pairing';
}

document.getElementById('sync-dashboard-tab')?.addEventListener('click', () => showDashboardTab('sync'));
document.getElementById('connections-tab')?.addEventListener('click', () => showDashboardTab('connections'));
document.getElementById('open-connections-button')?.addEventListener('click', () => showDashboardTab('connections'));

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
            ['Last seen', peerDevice.lastSeen ? formatLastSeen(peerDevice.lastSeen) : 'Not reported'],
            ['Security', peerDevice.online ? 'Registered certificate' : 'Certificate not currently verified'],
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
        const diagnosticsButton = document.createElement('button');
        diagnosticsButton.type = 'button';
        diagnosticsButton.className = 'test-device-button';
        diagnosticsButton.textContent = 'Test connection';
        const diagnosticsResult = document.createElement('span');
        diagnosticsResult.className = 'device-diagnostic-result';
        diagnosticsButton.addEventListener('click', async () => {
            diagnosticsButton.disabled = true;
            diagnosticsButton.textContent = 'Testing...';
            diagnosticsResult.textContent = '';
            try {
                const diagnostic = await TestPeerConnection(deviceAddress);
                diagnosticsResult.textContent = diagnostic.reachable
                    ? `Reachable · ${diagnostic.latencyMs} ms · mTLS verified`
                    : `Unavailable${diagnostic.errorDetail ? ` · ${diagnostic.errorDetail}` : ''}`;
            } catch (diagnosticError) {
                diagnosticsResult.textContent = `Test failed: ${diagnosticError}`;
            } finally {
                diagnosticsButton.disabled = false;
                diagnosticsButton.textContent = 'Test connection';
            }
        });
        const diagnosticsRow = document.createElement('div');
        diagnosticsRow.className = 'device-diagnostic-row';
        diagnosticsRow.append(diagnosticsButton, diagnosticsResult);
        deviceEntry.appendChild(diagnosticsRow);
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

    if (!registrationStatus.configured) {
        registrationContainer.textContent = 'Choose Coordinator role or enter a coordinator address.';
        return;
    }

    const stateMessages: Record<string, string> = {
        'not-configured': 'Not configured',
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
        ['Coordinator', registrationStatus.coordinatorAddress || 'Connecting'],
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
let desktopNotificationsEnabled = true;

// refreshDesktopPreferences loads the local notification choice saved in Settings.
async function refreshDesktopPreferences() {
    if (!hasWailsGo() || !hasWailsRuntime()) return;
    try {
        const preferences = await GetDesktopPreferences();
        desktopNotificationsEnabled = preferences.notificationsEnabled;
        if (desktopNotificationsEnabled) await InitializeNotifications();
    } catch {
        // Keep the interface usable when native notifications are unavailable.
    }
}

// notifyDesktop sends a small native notification without changing sync behavior on failure.
async function notifyDesktop(title: string, body: string) {
    if (!desktopNotificationsEnabled || !hasWailsRuntime()) return;
    try {
        if (await IsNotificationAvailable()) {
            await SendNotification({ id: `filesync-${Date.now()}`, title, body });
        }
    } catch {
        // Keep local synchronization independent from optional operating-system notifications.
    }
}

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
        if (!isCoordinator && clientControls) clientControls.after(saveCoordinatorButton);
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
clientModeInput?.addEventListener('change', async () => {
    registrationSettingsEdited = true;
    if (clientModeInput.checked && coordinatorAddressInput) coordinatorAddressInput.value = '';
    updateCoordinatorSecurityControls(!clientModeInput.checked);
    if (!clientModeInput.checked) return;
    // Demote immediately so selecting Client cannot leave the old coordinator accepting registrations.
    try {
        await ConfigureCoordinator(false, '', '');
        registrationSettingsEdited = false;
        await refreshRegistration();
    } catch (roleSwitchError) {
        const registrationStatusLabel = document.getElementById('registration-status');
        if (registrationStatusLabel) registrationStatusLabel.textContent = friendlyConnectionError(roleSwitchError);
    }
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

// Rabindra Neupane
// Loads concise persisted transfer results into the existing activity strip.
async function refreshTransferHistory() {
    if (!hasWailsGo() || transferInProgress || !recentFileActivity) return;
    try {
        const history = await GetTransferHistory(3);
        if (!history.length) return;
        recentFileActivity.replaceChildren();
        for (const entry of history) {
            const row = document.createElement('div');
            row.className = 'history-entry';
            const text = document.createElement('span');
            text.textContent = `${entry.fileName}: ${entry.outcome} — ${entry.chunksSent}/${entry.totalChunks} chunks, ${entry.chunkBytesSent} bytes`;
            const peer = entry.targetDeviceName || entry.targetAddress || 'local peer';
            const timestamp = entry.timestamp ? formatModifiedTime(entry.timestamp) : 'Unknown time';
            text.textContent = `${entry.fileName}: ${entry.outcome} · ${peer} · ${entry.chunksSent}/${entry.totalChunks} chunks · ${formatFileSize(entry.chunkBytesSent)} · ${timestamp}${entry.errorMessage ? ` · ${entry.errorMessage}` : ''}`;
            row.appendChild(text);
            if (entry.outcome === 'failed' && entry.targetAddress) {
                const retryButton = document.createElement('button');
                retryButton.type = 'button';
                retryButton.textContent = 'Retry';
                retryButton.addEventListener('click', async () => {
                    retryButton.disabled = true;
                    try { await SyncFile(entry.targetAddress, entry.fileName); await refreshTransferHistory(); }
                    finally { retryButton.disabled = false; }
                });
                row.appendChild(retryButton);
            }
            recentFileActivity.appendChild(row);
        }
    } catch {
        // Keep the last live activity message when stored metrics are unavailable.
    }
}

let transferInProgress = false;
// Rabindra Neupane
// Disables transfer action buttons while a sync, pull, or recovery is running.
function setTransferBusy(isBusy: boolean) {
    transferInProgress = isBusy;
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

    const fileNamesToTransfer = [...selectedFileNames];
    const activeActionButton = wholeFileMode ? wholeFileButton : syncNowButton;
    const buttonLabelElement = activeActionButton?.querySelector<HTMLElement>('.btn-label');
    const originalButtonLabel = buttonLabelElement?.textContent ?? activeActionButton?.textContent ?? '';
    const transferOutcomes: string[] = [];
    const technicalErrors: string[] = [];
    if (transferErrorDetails) transferErrorDetails.hidden = true;
    if (transferErrorText) transferErrorText.textContent = '';
    setTransferBusy(true);
    if (buttonLabelElement) buttonLabelElement.textContent = wholeFileMode ? 'Sending whole file...' : 'Syncing...';
    try {
        for (const targetPeer of destinationTargets) {
            const peerPrefix = destinationTargets.length > 1 ? `[${targetPeer.name}] ` : '';
            for (const [fileIndex, fileName] of fileNamesToTransfer.entries()) {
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
                } catch (transferError) {
                    transferOutcomes.push(`${peerPrefix}Failed to ${wholeFileMode ? 'send' : 'sync'} ${fileName}: ${friendlyTransferError(transferError)}`);
                    technicalErrors.push(`${peerPrefix}${fileName}: ${String(transferError ?? 'Unknown transfer error')}`);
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

pullFileButton?.addEventListener('click', async () => {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0 || !selectedDeviceAddress || selectedDeviceID === '__all__') {
        if (recentFileActivity) recentFileActivity.textContent = 'Select file(s) and one specific online peer to pull from.';
        return;
    }
    setTransferBusy(true);
    const pullOutcomes: string[] = [];
    try {
        for (const fileName of selectedFileNames) {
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
    setTransferBusy(true);
    const reconstructOutcomes: string[] = [];
    try {
        for (const fileName of selectedFileNames) {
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

// Opens the guided benchmark controls without changing the current workspace selection.
document.getElementById('open-benchmark-button')?.addEventListener('click', () => {
    const dialog = document.querySelector<HTMLDialogElement>('#benchmark-dialog');
    if (dialog && !dialog.open) dialog.showModal();
});

// Runs one controlled comparison against the selected single online destination.
document.getElementById('run-benchmark-button')?.addEventListener('click', async () => {
    const result = document.getElementById('benchmark-result');
    const button = document.querySelector<HTMLButtonElement>('#run-benchmark-button');
    const size = Number((document.querySelector<HTMLSelectElement>('#benchmark-size'))?.value ?? 0);
    const chunkSize = Number((document.querySelector<HTMLSelectElement>('#benchmark-chunk-size'))?.value ?? 0);
    const editLocation = (document.querySelector<HTMLSelectElement>('#benchmark-edit-location'))?.value ?? '';
    if (!selectedDeviceAddress || selectedDeviceAddress === '__all__') {
        if (result) result.textContent = 'Select one online destination before running a benchmark.';
        return;
    }
    if (button) { button.disabled = true; button.textContent = 'Running comparison...'; }
    try {
        if (result) result.textContent = 'Creating deterministic fixture, syncing baseline, then measuring both modes...';
        const comparison = await RunGuidedBenchmark(selectedDeviceAddress, size, chunkSize, editLocation);
        if (result) result.textContent = `Verified ${comparison.fileName}: incremental ${formatFileSize(comparison.incrementalBytes)} in ${comparison.incrementalMs.toFixed(1)} ms (${comparison.chunksSent}/${comparison.totalChunks} chunks) vs whole-file ${formatFileSize(comparison.wholeFileBytes)} in ${comparison.wholeFileMs.toFixed(1)} ms. Saved ${comparison.bytesSavedPercent.toFixed(1)}%.`;
        await refreshSyncedFiles();
        await refreshTransferHistory();
    } catch (benchmarkError) {
        if (result) result.textContent = `Benchmark failed: ${friendlyTransferError(benchmarkError)}`;
    } finally {
        if (button) { button.disabled = false; button.textContent = 'Run comparison'; }
    }
});

// Exports the on-disk measurement ledger as Markdown and CSV evidence.
document.getElementById('export-benchmark-button')?.addEventListener('click', async () => {
    const result = document.getElementById('benchmark-result');
    const button = document.querySelector<HTMLButtonElement>('#export-benchmark-button');
    if (button) { button.disabled = true; button.textContent = 'Exporting...'; }
    try {
        const reportPath = await ExportBenchmarkReport();
        if (result) result.textContent = `Benchmark report exported to ${reportPath}`;
    } catch (exportError) {
        if (result) result.textContent = `Export failed: ${exportError}`;
    } finally {
        if (button) { button.disabled = false; button.textContent = 'Export report'; }
    }
});


// Rabindra Neupane
// File picker implementation: Nisham Karki. Working-folder selection: Rabindra Neupane.
const selectFileButton = document.querySelector<HTMLButtonElement>('#select-file-button');
let fileListRefreshing = false;
let fileListSignature = '';

// Rabindra Neupane
// Caps the file table scroll height to six visible rows.
function sizeFileList() {
    const scrollViewport = document.querySelector<HTMLElement>('.file-table-scroll');
    const filesTableElement = document.querySelector<HTMLTableElement>('.file-table');
    if (!scrollViewport || !filesTableElement) return;
    const tableRows = filesTableElement.tBodies[0]?.rows;
    if (!tableRows?.length) return;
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
        checkboxInput.closest('tr')?.classList.toggle('selected-file', checkboxInput.checked);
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

// Rabindra Neupane
// Loads backend-verified integrity metadata for the selected workspace file.
async function showFileIntegrityDetails(fileName: string) {
    const inspector = document.getElementById('file-integrity-inspector');
    const title = document.getElementById('integrity-file-name');
    const list = document.getElementById('integrity-details-list');
    if (!inspector || !title || !list) return;
    title.textContent = fileName;
    list.replaceChildren();
    inspector.hidden = false;
    try {
        const details = await GetFileIntegrityDetails(fileName);
        const values: Array<[string, string]> = [
            ['Sync state', details.syncState],
            ['SHA-256', details.sha256],
            ['Chunk size', `${Math.round(details.chunkSize / 1024)} KiB`],
            ['Verified chunks', `${details.verifiedChunks} / ${details.totalChunks}`],
            ['Last synced', details.lastSyncedAt || 'Not synced yet'],
            ['Bytes saved', `${details.lastBytesSavedPercent.toFixed(1)}%`],
        ];
        for (const [label, value] of values) {
            const detailLabel = document.createElement('dt');
            detailLabel.textContent = label;
            const detailValue = document.createElement('dd');
            detailValue.textContent = value;
            list.append(detailLabel, detailValue);
        }
    } catch (detailsError) {
        const errorValue = document.createElement('dd');
        errorValue.textContent = `Unable to load integrity details: ${detailsError}`;
        list.append(errorValue);
    }
}

// Runs a safe distributed recovery for the file currently displayed in the inspector.
async function recoverInspectorChunks(simulateMissingChunk: boolean) {
    const inspectorTitle = document.getElementById('integrity-file-name');
    const status = document.getElementById('integrity-action-status');
    const recoverButton = document.querySelector<HTMLButtonElement>('#recover-peer-chunks-button');
    const simulateButton = document.querySelector<HTMLButtonElement>('#simulate-missing-chunk-button');
    const fileName = inspectorTitle?.textContent ?? '';
    if (!fileName || fileName === 'File integrity details') return;
    if (recoverButton) recoverButton.disabled = true;
    if (simulateButton) simulateButton.disabled = true;
    try {
        if (simulateMissingChunk) {
            if (status) status.textContent = 'Removing one cached chunk for the recovery demonstration...';
            await SimulateMissingLocalChunks(fileName);
        }
        if (status) status.textContent = 'Locating verified chunks on registered peers...';
        const recovery = await RecoverMissingChunksFromPeers(fileName);
        const providers = recovery.suppliedBy.length
            ? ` Supplied by ${[...new Set(recovery.suppliedBy.map(chunk => chunk.peerName || chunk.peerId || 'peer'))].join(', ')}.`
            : ' All cached chunks were already verified.';
        if (status) status.textContent = `Recovery complete: ${recovery.recoveredChunks} chunk(s) retrieved and reconstruction verified.${providers}`;
        await showFileIntegrityDetails(fileName);
    } catch (recoveryError) {
        if (status) status.textContent = `Recovery failed: ${recoveryError}`;
    } finally {
        if (recoverButton) recoverButton.disabled = false;
        if (simulateButton) simulateButton.disabled = false;
    }
}

// Rabindra Neupane
// Closes the inspector without changing file selection.
document.getElementById('close-integrity-inspector')?.addEventListener('click', () => {
    const inspector = document.getElementById('file-integrity-inspector');
    if (inspector) inspector.hidden = true;
});
document.getElementById('recover-peer-chunks-button')?.addEventListener('click', () => { void recoverInspectorChunks(false); });
document.getElementById('simulate-missing-chunk-button')?.addEventListener('click', () => { void recoverInspectorChunks(true); });
document.getElementById('check-peer-chunks-button')?.addEventListener('click', async () => {
    const fileName = document.getElementById('integrity-file-name')?.textContent ?? '';
    const status = document.getElementById('integrity-action-status');
    const button = document.querySelector<HTMLButtonElement>('#check-peer-chunks-button');
    if (!fileName || fileName === 'File integrity details') return;
    if (button) { button.disabled = true; button.textContent = 'Checking peers...'; }
    try {
        const availability = await GetPeerChunkAvailability(fileName);
        const peerNames = [...new Set(availability.flatMap(chunk => chunk.devices.map(device => device.name || device.id)))];
        const availableChunks = availability.filter(chunk => chunk.devices.length > 0).length;
        if (status) status.textContent = peerNames.length
            ? `${availableChunks}/${availability.length} chunks are available from: ${peerNames.join(', ')}.`
            : `No online peer currently reports chunks for ${fileName}.`;
    } catch (availabilityError) {
        if (status) status.textContent = `Cannot check peer availability: ${availabilityError}`;
    } finally {
        if (button) { button.disabled = false; button.textContent = 'Show peer chunk availability'; }
    }
});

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
        for (const fileName of selectedFileNames) {
            if (!syncedFiles.some(syncedFile => syncedFile.name === fileName)) selectedFileNames.delete(fileName);
        }
        updateFileSelection();
        const tableSignature = JSON.stringify({ syncedFiles, fileStatuses });
        if (tableSignature !== fileListSignature) {
            const fileTableBody = document.getElementById('synced-file-list');
            if (!fileTableBody) return;
            fileTableBody.replaceChildren();
            for (const syncedFile of syncedFiles) {
                const fileRow = document.createElement('tr');
                const checkboxCell = document.createElement('td');
                const nameCell = document.createElement('td');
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
                    if (isChecked) void showFileIntegrityDetails(syncedFile.name);
                };
                fileCheckbox.addEventListener('change', () => {
                    toggleSelection(fileCheckbox.checked);
                });
                for (const clickableCell of [checkboxCell, nameCell]) {
                    clickableCell.addEventListener('click', clickEvent => {
                        if (clickEvent.target === fileCheckbox) return;
                        toggleSelection(!selectedFileNames.has(syncedFile.name));
                    });
                }
                checkboxCell.appendChild(fileCheckbox);
                nameCell.textContent = syncedFile.name;
                fileRow.appendChild(checkboxCell);
                fileRow.appendChild(nameCell);
                const syncStatus = fileStatuses[syncedFile.name] || 'Local only';
                for (const [columnIndex, cellText] of [syncStatus, formatFileSize(syncedFile.size), formatModifiedTime(syncedFile.modified)].entries()) {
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
                const detailsCell = document.createElement('td');
                const detailsButton = document.createElement('button');
                detailsButton.type = 'button';
                detailsButton.className = 'file-details-button';
                detailsButton.textContent = 'Details';
                detailsButton.addEventListener('click', () => { void showFileIntegrityDetails(syncedFile.name); });
                detailsCell.appendChild(detailsButton);
                fileRow.appendChild(detailsCell);
                fileTableBody.appendChild(fileRow);
            }
            sizeFileList();
            fileListSignature = tableSignature;
        }
        const tableScroll = document.getElementById('file-table-scroll');
        const emptyState = document.getElementById('file-empty-state');
        if (tableScroll) tableScroll.hidden = syncedFiles.length === 0;
        if (emptyState) emptyState.hidden = syncedFiles.length > 0;
        if (fileListStatus) fileListStatus.textContent = syncedFiles.length ? `${syncedFiles.length} file(s) available` : '0 files in Synced Files';
    } catch (fileListError) {
        if (fileListStatus) fileListStatus.textContent = `Cannot load Synced Files: ${fileListError}`;
    } finally {
        fileListRefreshing = false;
    }
}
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
void refreshTransferHistory();
updateTransferActionAvailability();
const fileListTimer = window.setInterval(() => { void refreshSyncedFiles(); }, 2000);
const transferHistoryTimer = window.setInterval(() => { void refreshTransferHistory(); }, 5000);
window.addEventListener('beforeunload', () => { window.clearInterval(fileListTimer); window.clearInterval(transferHistoryTimer); });

///// Nisham Karki
let recentActivites: string[] = [];

if (hasWailsRuntime()) {
    // Render the richer progress strip after the legacy activity text has been updated.
    EventsOn('transfer-progress', (progress: { fileName: string; totalChunks: number; reusedChunks: number; chunksSent: number; bytesSent: number; speedBytesPerSec: number; etaSeconds: number; status: string; resumed: boolean }) => {
        const strip = document.getElementById('transfer-progress-strip');
        const title = document.getElementById('transfer-progress-title');
        const percent = document.getElementById('transfer-progress-percent');
        const fill = document.getElementById('transfer-progress-fill');
        const metadata = document.getElementById('transfer-progress-meta');
        const resumeBanner = document.getElementById('transfer-resume-banner');
        const transferChunks = Math.max(1, progress.totalChunks - progress.reusedChunks);
        const completedChunks = progress.status === 'completed' ? transferChunks : progress.chunksSent;
        const progressPercent = Math.max(0, Math.min(100, Math.round((completedChunks / transferChunks) * 100)));
        if (strip) strip.hidden = false;
        if (title) title.textContent = `${progress.fileName || 'Transfer'} — ${progress.status}`;
        if (percent) percent.textContent = `${progressPercent}%`;
        if (fill) fill.style.width = `${progressPercent}%`;
        const speed = progress.speedBytesPerSec > 0 ? `${formatFileSize(progress.speedBytesPerSec)}/s` : 'Calculating speed';
        const eta = progress.etaSeconds > 0 ? `ETA ${Math.ceil(progress.etaSeconds)}s` : progress.status === 'completed' ? 'Completed' : '';
        if (metadata) metadata.textContent = `${progress.chunksSent}/${progress.totalChunks} chunks · ${formatFileSize(progress.bytesSent)} sent · ${speed}${eta ? ` · ${eta}` : ''}`;
        if (resumeBanner) {
            resumeBanner.hidden = !(progress.resumed && progress.reusedChunks > 0);
            resumeBanner.textContent = progress.resumed ? `Resuming: ${progress.reusedChunks.toLocaleString()} verified chunks reused — transferring ${Math.max(0, progress.totalChunks - progress.reusedChunks)} remaining chunks.` : '';
        }
    });

    EventsOn('file-change', (modifiedFile: string) => {
        void refreshSyncedFiles();
        recentActivites.unshift(modifiedFile);
        recentActivites = recentActivites.slice(0, 5);
        if (recentFileActivity && !transferInProgress) {
            recentFileActivity.textContent = recentActivites.join('\n');
        }
    });

    EventsOn('auto-sync-result', (autoSyncMessage: string) => {
        void refreshSyncedFiles();
        recentActivites.unshift(autoSyncMessage);
        recentActivites = recentActivites.slice(0, 5);
        if (recentFileActivity && !transferInProgress) {
            recentFileActivity.textContent = recentActivites.join('\n');
        }
        void notifyDesktop('FileSync automatic sync', autoSyncMessage);
    });

    EventsOn('conflict-detected', (conflictMessage: string) => {
        void notifyDesktop('FileSync conflict detected', conflictMessage || 'A file needs your attention.');
    });

    EventsOn('settings-updated', () => {
        void refreshWorkspaceControlsFromSettings();
        void refreshSyncedFiles();
    });
}

window.addEventListener('filesync-desktop-preferences-changed', () => { void refreshDesktopPreferences(); });
window.addEventListener('filesync-registration-changed', () => { void refreshRegistration(); });

// Rabindra Neupane
void refreshRegistration();
void refreshDesktopPreferences();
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
