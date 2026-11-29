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
    SetChunkSize,
    GetAutoSync,
    SetAutoSync,
    GetFileSyncStatuses,
    ConfigureCoordinator,
    GetRegistrationStatus,
    GetRegisteredDevices,
    StartCoordinatorPairing,
    GetCoordinatorPairingStatus,
    RemoveRegisteredDevice
} from '../wailsjs/go/main/App';

// EventsOn listens for events sent from Go, like the file changes from fileWatcher.go
import { EventsOn } from '../wailsjs/runtime/runtime';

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
                    <h1 id="workspace-title">Sync Workspace</h1>
                    <p><span class="folder-dot"></span><span>Synced Files</span></p>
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
                        <p id="recent-activity">No recent activity</p>
                        <details id="transfer-error-details" hidden>
                            <summary>Technical details</summary>
                            <pre id="transfer-error-text"></pre>
                        </details>
                    </div>
                </details>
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
// showDashboardTab displays one workspace and updates accessible tab state.
function showDashboardTab(tab: 'sync' | 'connections') {
    const syncButton = document.querySelector<HTMLButtonElement>('#sync-dashboard-tab');
    const connectionsButton = document.querySelector<HTMLButtonElement>('#connections-tab');
    const syncPanel = document.getElementById('sync-dashboard-panel');
    const connectionsPanel = document.getElementById('connections-panel');
    if (!syncButton || !connectionsButton || !syncPanel || !connectionsPanel) return;

    const showingSync = tab === 'sync';
    syncPanel.hidden = !showingSync;
    connectionsPanel.hidden = showingSync;
    syncButton.classList.toggle('active-tab', showingSync);
    connectionsButton.classList.toggle('active-tab', !showingSync);
    syncButton.setAttribute('aria-selected', String(showingSync));
    connectionsButton.setAttribute('aria-selected', String(!showingSync));
    const workspaceTitle = document.getElementById('workspace-title');
    if (workspaceTitle) workspaceTitle.textContent = showingSync ? 'Sync Workspace' : 'Connections & Peers';
}

document.getElementById('sync-dashboard-tab')?.addEventListener('click', () => showDashboardTab('sync'));
document.getElementById('connections-tab')?.addEventListener('click', () => showDashboardTab('connections'));
document.getElementById('open-connections-button')?.addEventListener('click', () => showDashboardTab('connections'));

// Rabindra Neupane
// Scans the network for a coordinator. Only runs when the user clicks Find Coordinator.
async function findCoordinator() {
    if (coordinatorSearchRunning) return;
    coordinatorSearchRunning = true;
    showingDiscovery = true;
    selectedDeviceAddress = null;
    const container = document.getElementById('coordinator-search-results');
    if (container) container.textContent = 'Searching for coordinators...';
    const button = document.querySelector<HTMLButtonElement>('#find-coordinator-button');
    if (button) button.disabled = true;
    try {
        const devices = await DiscoverDevices();
        if (showingDiscovery) renderDevices((devices || []).filter(device => device.coordinator));
    } catch (error) {
        if (showingDiscovery && container) container.textContent = `Coordinator search failed: ${error}`;
    } finally {
        coordinatorSearchRunning = false;
        if (button) button.disabled = false;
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

type ListedDevice = { id: string; name: string; ip: string; port: number; online: boolean; lastSeen?: string; coordinator?: boolean };

function listedDeviceAddress(device: ListedDevice): string {
    return device.ip.includes(':') ? `[${device.ip}]:${device.port}` : `${device.ip}:${device.port}`;
}

function selectSyncDestination(nextValue: string) {
    const destinationStatus = document.getElementById('sync-destination-status');
    if (nextValue === '__all__') {
        const onlineCount = latestRegisteredDevices.filter(d => d.online && d.id !== ownDeviceID).length;
        selectedDeviceID = '__all__';
        selectedDeviceAddress = '__all__';
        if (destinationStatus) {
            destinationStatus.textContent = `Selected: All online peers (${onlineCount})`;
        }
        document.querySelectorAll<HTMLElement>('#connected-devices .device').forEach(deviceCard => {
            deviceCard.classList.remove('selected-device');
        });
        renderPeerPicker(latestRegisteredDevices);
        void syncAutoSyncSetting();
        return;
    }
    const selectedDevice = latestRegisteredDevices.find(device => device.id === nextValue && device.online);
    selectedDeviceID = selectedDevice?.id ?? null;
    selectedDeviceAddress = selectedDevice ? listedDeviceAddress(selectedDevice) : null;

    if (destinationStatus) {
        destinationStatus.textContent = selectedDevice
            ? `Selected: ${selectedDevice.name || 'Unknown device'} (${selectedDeviceAddress})`
            : 'Choose an online destination.';
    }
    document.querySelectorAll<HTMLElement>('#connected-devices .device').forEach(deviceCard => {
        deviceCard.classList.toggle('selected-device', deviceCard.dataset.deviceId === selectedDeviceID);
    });
    renderPeerPicker(latestRegisteredDevices);
    void syncAutoSyncSetting();
}

function renderSyncDestinations(devices: ListedDevice[]) {
    latestRegisteredDevices = devices;
    const destinationStatus = document.getElementById('sync-destination-status');
    if (!destinationStatus) return;

    const onlinePeers = devices.filter(device => device.online && device.id !== ownDeviceID);
    if (selectedDeviceID === '__all__' && onlinePeers.length > 0) {
        selectedDeviceAddress = '__all__';
        destinationStatus.textContent = `Selected: All online peers (${onlinePeers.length})`;
        renderPeerPicker(devices);
        return;
    }

    const selectedDevice = devices.find(device => device.id === selectedDeviceID && device.online);
    if (selectedDevice) {
        selectedDeviceAddress = listedDeviceAddress(selectedDevice);
        destinationStatus.textContent = `Selected: ${selectedDevice.name || 'Unknown device'} (${selectedDeviceAddress})`;
        renderPeerPicker(devices);
        return;
    }

    selectedDeviceID = null;
    selectedDeviceAddress = null;
    destinationStatus.textContent = onlinePeers.length > 0
        ? 'No destination selected.'
        : 'No other online devices are available.';
    renderPeerPicker(devices);
}

function closePeerPopover() {
    const popover = document.getElementById('peer-picker-popover') as (HTMLElement & { hidePopover?: () => void }) | null;
    if (!popover) return;
    try {
        popover.hidePopover?.();
    } catch {
        // Ignore when already closed or unsupported.
    }
}

function renderPeerPicker(devices: ListedDevice[]) {
    const trigger = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    const popover = document.getElementById('peer-picker-popover');
    if (!trigger || !popover) return;

    const peers = devices.filter(device => device.online && device.id !== ownDeviceID);
    const chosen = peers.find(device => device.id === selectedDeviceID);
    const triggerLabel = selectedDeviceID === '__all__' && peers.length > 0
        ? `All online peers (${peers.length})`
        : chosen
            ? `${chosen.name || 'Unknown device'} — ${listedDeviceAddress(chosen)}`
            : 'Select an online device';

    const labelSpan = document.createElement('span');
    labelSpan.className = 'peer-picker-label';
    labelSpan.textContent = triggerLabel;
    const chevronSlot = document.createElement('span');
    chevronSlot.className = 'icon-slot-16 peer-picker-chevron';
    chevronSlot.appendChild(createLucideIcon(ChevronDown, { size: 15 }));
    trigger.replaceChildren(labelSpan, chevronSlot);
    popover.replaceChildren();

    if (peers.length === 0) {
        const empty = document.createElement('p');
        empty.className = 'muted-text';
        empty.textContent = 'No online peers are available.';
        popover.appendChild(empty);
        return;
    }

    if (peers.length > 1) {
        const allOption = document.createElement('button');
        allOption.type = 'button';
        allOption.className = 'peer-option';
        allOption.classList.toggle('is-selected', selectedDeviceID === '__all__');
        allOption.setAttribute('role', 'option');
        allOption.setAttribute('aria-selected', String(selectedDeviceID === '__all__'));
        const dot = document.createElement('span');
        dot.className = 'peer-dot';
        const text = document.createElement('span');
        const name = document.createElement('strong');
        name.textContent = `All online peers (${peers.length})`;
        const detail = document.createElement('small');
        detail.textContent = 'Sync selected files to every connected device';
        text.append(name, detail);
        allOption.append(dot, text);
        allOption.addEventListener('click', () => {
            selectSyncDestination(selectedDeviceID === '__all__' ? '' : '__all__');
            closePeerPopover();
        });
        popover.appendChild(allOption);
    }

    for (const device of peers) {
        const option = document.createElement('button');
        option.type = 'button';
        option.className = 'peer-option';
        option.classList.toggle('is-selected', device.id === selectedDeviceID);
        option.setAttribute('role', 'option');
        option.setAttribute('aria-selected', String(device.id === selectedDeviceID));
        const dot = document.createElement('span');
        dot.className = 'peer-dot';
        const text = document.createElement('span');
        const name = document.createElement('strong');
        name.textContent = device.name || 'Unknown device';
        const address = document.createElement('small');
        address.textContent = `${listedDeviceAddress(device)}${device.coordinator ? ' · Coordinator' : ''}`;
        text.append(name, address);
        option.append(dot, text);
        option.addEventListener('click', () => {
            selectSyncDestination(device.id === selectedDeviceID ? '' : device.id);
            closePeerPopover();
        });
        popover.appendChild(option);
    }
}

document.getElementById('peer-picker-popover')?.addEventListener('toggle', event => {
    const trigger = document.querySelector<HTMLButtonElement>('#peer-picker-trigger');
    const toggleEvent = event as ToggleEvent;
    trigger?.setAttribute('aria-expanded', String(toggleEvent.newState === 'open'));
});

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
function renderDevices(devices: ListedDevice[]) {
    const containerID = showingDiscovery ? 'coordinator-search-results' : 'connected-devices';
    const container = document.getElementById(containerID);
    if (!container) return;
    const previousAddress = selectedDeviceAddress;
    if (!showingDiscovery) selectedDeviceAddress = null;
    container.replaceChildren();
    const peers = devices
        .filter(device => !ownDeviceID || device.id !== ownDeviceID)
        .sort((a, b) => Number(b.online) - Number(a.online));
    if (peers.length === 0) {
        if (!showingDiscovery) renderSyncDestinations([]);
        container.textContent = showingDiscovery ? 'No coordinator found. Start one on another computer or enter its address manually.' : 'No other registered devices yet.';
        return;
    }
    for (const device of peers) {
        const address = listedDeviceAddress(device);
        const row = document.createElement('button');
        row.type = 'button';
        row.className = 'device';
        row.dataset.deviceId = device.id;
        row.disabled = !device.online;
        if (device.lastSeen) row.title = `Last seen: ${formatLastSeen(device.lastSeen)}\nDevice ID: ${device.id}`;
        if (showingDiscovery) {
            appendDetailRows(row, [
                ['Coordinator', device.name || 'Unknown device'],
                ['Address', address],
                ['Status', 'Available — click to select']
            ]);
            row.addEventListener('click', () => {
                const mode = document.querySelector<HTMLInputElement>('#coordinator-mode');
                const clientModeInput = document.querySelector<HTMLInputElement>('#client-mode');
                const input = document.querySelector<HTMLInputElement>('#coordinator-address');
                if (!mode || !input) return;
                mode.checked = false;
                if (clientModeInput) clientModeInput.checked = true;
                input.disabled = false;
                input.value = address;
                registrationSettingsEdited = true;
                updateCoordinatorSecurityControls(false);
                const label = document.getElementById('registration-status');
                if (label) label.textContent = 'Coordinator selected. Enter its pairing code and click Connect.';
            });
            container.appendChild(row);
            continue;
        }
        appendDetailRows(row, [
            ['Device name', device.name || 'Unknown device'],
            ['Device ID', device.id || 'Not assigned'],
            ['Address', address],
            ['Status', device.online ? 'Online' : 'Offline'],
            ['Role', device.coordinator ? 'Coordinator' : 'Client']
        ]);
        const selected = selectedDeviceID ? device.id === selectedDeviceID : address === previousAddress;
        if (selected && device.online) {
            selectedDeviceAddress = address;
            row.classList.add('selected-device');
        }
        row.addEventListener('click', () => {
            if (!device.online) return;
            const deselecting = selectedDeviceID === device.id;
            selectedDeviceID = deselecting ? null : (device.id || null);
            selectedDeviceAddress = deselecting ? null : address;
            container.querySelectorAll('.device').forEach(element => element.classList.remove('selected-device'));
            if (!deselecting) row.classList.add('selected-device');
            renderSyncDestinations(peers);
            void syncAutoSyncSetting();
        });
        const deviceEntry = document.createElement('div');
        deviceEntry.className = 'device-entry';
        deviceEntry.appendChild(row);
        if (ownDeviceIsCoordinator && !device.coordinator) {
            const removeButton = document.createElement('button');
            removeButton.type = 'button';
            removeButton.className = 'remove-device-button';
            removeButton.append(createLucideIcon(Trash2, { size: 13 }), document.createTextNode('Remove device'));
            removeButton.addEventListener('click', async () => {
                if (!window.confirm(`Remove ${device.name || 'this device'} from the coordinator?`)) return;
                removeButton.disabled = true;
                try {
                    await RemoveRegisteredDevice(device.id);
                    if (selectedDeviceID === device.id) {
                        selectedDeviceID = null;
                        selectedDeviceAddress = null;
                    }
                    await refreshRegistration();
                } catch (error) {
                    window.alert(`Cannot remove device: ${error}`);
                    removeButton.disabled = false;
                }
            });
            deviceEntry.appendChild(removeButton);
        }
        container.appendChild(deviceEntry);
    }
    if (!showingDiscovery) renderSyncDestinations(peers);
}

// Rabindra Neupane
function appendDetailRows(container: HTMLElement, details: string[][]) {
    container.replaceChildren();
    for (const [detailLabel, detailValue] of details) {
        const detailRow = document.createElement('div');
        detailRow.className = 'registration-detail-row';

        const labelElement = document.createElement('span');
        labelElement.className = 'registration-detail-label';
        labelElement.textContent = `${detailLabel}:`;

        const valueElement = document.createElement('span');
        valueElement.className = 'registration-detail-value';
        valueElement.textContent = detailValue;

        detailRow.append(labelElement, valueElement);
        container.appendChild(detailRow);
    }
}

// Rabindra Neupane
function friendlyConnectionError(error: unknown): string {
    const message = String(error ?? '').toLowerCase();
    if (message.includes('deadline exceeded') || message.includes('timed out')) {
        return 'Coordinator did not respond. Confirm FileSync is open and both computers are on the same network.';
    }
    if (message.includes('connection refused')) {
        return 'The computer was found, but FileSync is not accepting connections on port 8080.';
    }
    if (message.includes('pairing is closed')) {
        return 'Pairing is closed. Ask the coordinator to click Allow New Devices.';
    }
    if (message.includes('pairing code is invalid') || message.includes('pairing code is incorrect')) {
        return 'Incorrect pairing code. Check the code shown on the coordinator.';
    }
    if (message.includes('too many pairing attempts')) {
        return 'Too many incorrect pairing attempts. Wait five minutes before trying again.';
    }
    if (message.includes('authentication') || message.includes('not registered')) {
        return 'This device is not authenticated. Pair it with the coordinator again.';
    }
    if (message.includes('unavailable')) {
        return 'Coordinator unavailable. Check its address, firewall permission, and network connection.';
    }
    return String(error ?? 'Connection failed.');
}

// Rabindra Neupane
function friendlyTransferError(error: unknown): string {
    const message = String(error ?? '').toLowerCase();
    if (message.includes('deadline exceeded') || message.includes('timed out')) {
        return 'Destination device did not respond. Confirm FileSync is open and both computers are on the same network.';
    }
    if (message.includes('connection refused')) {
        return 'The destination was found, but FileSync is not accepting connections on port 8080.';
    }
    return String(error ?? 'Transfer failed.');
}

// Rabindra Neupane
function updateConnectionNavigation(status: Awaited<ReturnType<typeof GetRegistrationStatus>>) {
    const statusDot = document.getElementById('connection-tab-status');
    const connectionBanner = document.getElementById('connection-banner');
    const bannerMessage = document.getElementById('connection-banner-message');
    statusDot?.classList.toggle('status-online', status.registered);
    statusDot?.classList.toggle('status-attention', !status.registered);

    if (connectionBanner) connectionBanner.hidden = status.registered;
    if (bannerMessage && !status.registered) {
        bannerMessage.textContent = status.state === 'revoked'
            ? 'This registration was removed. Pair the device again in Connections.'
            : status.state === 'pairing-required'
                ? 'Enter a valid pairing code in Connections before syncing.'
                : 'Finish connection setup before syncing files.';
    }

    if (!registrationTabInitialized) {
        showDashboardTab(status.registered ? 'sync' : 'connections');
        registrationTabInitialized = true;
    }
}

// Rabindra Neupane
function renderRegistrationStatus(
    container: HTMLElement,
    status: Awaited<ReturnType<typeof GetRegistrationStatus>>
) {
    updateConnectionNavigation(status);

    pairingAttemptsRemaining = status.pairingAttemptsRemaining ?? 5;
    pairingBlockedUntil = status.pairingBlockedUntil
        ? new Date(status.pairingBlockedUntil).getTime()
        : 0;
    registrationRetryUntil = !status.registered && status.retryInSeconds > 0
        ? Date.now() + status.retryInSeconds * 1000
        : 0;
    renderPairingLockout();

    if (!status.configured) {
        container.textContent = 'Choose Coordinator role or enter a coordinator address.';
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
        'reconnecting': status.retryInSeconds > 0
            ? `Coordinator unavailable — retrying in ${status.retryInSeconds} seconds`
            : 'Coordinator unavailable — retrying',
        'revoked': 'Registration removed — pair this device again'
    };
    const registrationState = stateMessages[status.state]
        ?? (status.lastError ? friendlyConnectionError(status.lastError) : 'Connecting');
    appendDetailRows(container, [
        ['Role', status.coordinator ? 'Coordinator' : 'Client'],
        ['Device name', status.deviceName || 'Unknown device'],
        ['Coordinator', status.coordinatorAddress || 'Connecting'],
        ['Status', registrationState],
        ['Device ID', status.deviceId || 'Not assigned']
    ]);

    const connectionHelp = document.getElementById('connection-help');
    if (connectionHelp) {
        connectionHelp.replaceChildren();
        if (!status.registered && status.lastError) {
            const retryMessage = document.createElement('p');
            retryMessage.id = 'registration-retry-message';
            retryMessage.textContent = pairingBlockedUntil > Date.now()
                ? 'Registration is paused until the lockout timer reaches zero.'
                : status.state === 'pairing-required' || status.state === 'revoked'
                    ? 'Automatic registration is paused until a new pairing code is submitted.'
                    : status.retryInSeconds > 0
                        ? `Registration will retry automatically in about ${status.retryInSeconds} seconds.`
                        : 'Registration will retry automatically.';
            const details = document.createElement('details');
            const summary = document.createElement('summary');
            summary.textContent = 'Technical details';
            const technicalError = document.createElement('pre');
            technicalError.textContent = status.lastError;
            details.append(summary, technicalError);
            connectionHelp.append(retryMessage, details);
            renderRegistrationRetryCountdown();
        }
    }
}

const hasWailsGo = () => Boolean((window as { go?: unknown }).go);
const hasWailsRuntime = () => Boolean((window as { runtime?: unknown }).runtime);

// Rabindra Neupane
async function refreshRegistration() {
    if (!hasWailsGo()) {
        const label = document.getElementById('registration-status');
        if (label) label.textContent = 'Run via FileSync.exe or wails dev to connect to coordinator.';
        const sidebarName = document.getElementById('sidebar-device-name');
        const sidebarAddress = document.getElementById('sidebar-device-address');
        if (sidebarName) sidebarName.textContent = 'Local Preview';
        if (sidebarAddress) sidebarAddress.textContent = 'Offline mode';
        const banner = document.getElementById('connection-banner');
        if (banner) banner.hidden = false;
        const emptyState = document.getElementById('file-empty-state');
        const tableScroll = document.getElementById('file-table-scroll');
        if (tableScroll) tableScroll.hidden = true;
        if (emptyState) emptyState.hidden = false;
        const status = document.getElementById('file-list-status');
        if (status) status.textContent = '0 files in Synced Files';
        renderPeerPicker([]);
        return;
    }
    if (registrationRefreshRunning) return;
    registrationRefreshRunning = true;
    const label = document.getElementById('registration-status');
    try {
        const status = await GetRegistrationStatus();
        ownDeviceID = status.deviceId;
        ownDeviceName = status.deviceName;
        ownDeviceAddress = status.localAddress;
        ownDeviceIsCoordinator = status.coordinator;

        const sidebarName = document.getElementById('sidebar-device-name');
        const sidebarAddress = document.getElementById('sidebar-device-address');
        const sidebarRole = document.getElementById('sidebar-role');
        const connectionDot = document.getElementById('connection-tab-status');
        if (sidebarName) sidebarName.textContent = status.deviceName || 'This device';
        if (sidebarAddress) sidebarAddress.textContent = status.localAddress || 'Address unavailable';
        if (sidebarRole) sidebarRole.textContent = status.coordinator ? 'Coordinator' : 'Client';
        if (connectionDot) {
            connectionDot.classList.toggle('status-online', status.registered);
            connectionDot.classList.toggle('status-attention', !status.registered && status.configured);
        }

        const mode = document.querySelector<HTMLInputElement>('#coordinator-mode');
        const clientModeInput = document.querySelector<HTMLInputElement>('#client-mode');
        const address = document.querySelector<HTMLInputElement>('#coordinator-address');
        if (!registrationSettingsLoaded && !registrationSettingsEdited && mode && address) {
            mode.checked = status.coordinator;
            if (clientModeInput) clientModeInput.checked = !status.coordinator;
            address.value = '';
            address.disabled = mode.checked;
        }
        const displayedCoordinatorMode = registrationSettingsEdited
            ? (mode?.checked ?? status.coordinator)
            : status.coordinator;
        updateCoordinatorSecurityControls(displayedCoordinatorMode);
        registrationSettingsLoaded = true;
        if (label) {
            renderRegistrationStatus(label, status);
            showPendingRole(displayedCoordinatorMode);
        }
        if ((!status.configured || !status.registered) && !showingDiscovery) renderDevices([]);
        if (status.configured && status.registered && !showingDiscovery) {
            const devices = await GetRegisteredDevices();
            if (!showingDiscovery) renderDevices(devices);
        }
        if (status.registered && !status.coordinator) {
            const pairingCode = document.querySelector<HTMLInputElement>('#pairing-code');
            if (pairingCode) pairingCode.value = '';
        }
        if (status.coordinator) await refreshPairingStatus();
    } catch (error) {
        if (label) label.textContent = friendlyConnectionError(error);
        showConnectionHelp(error);
        if (!showingDiscovery) {
            selectedDeviceAddress = null;
            const container = document.getElementById('connected-devices');
            if (container) container.textContent = 'Coordinator unavailable. Registration will retry automatically.';
        }
    } finally {
        registrationRefreshRunning = false;
    }
}

const coordinatorMode = document.querySelector<HTMLInputElement>('#coordinator-mode');
const clientMode = document.querySelector<HTMLInputElement>('#client-mode');
const coordinatorAddress = document.querySelector<HTMLInputElement>('#coordinator-address');
const pairingCodeInput = document.querySelector<HTMLInputElement>('#pairing-code');
const startPairingButton = document.querySelector<HTMLButtonElement>('#start-pairing-button');
const saveCoordinatorButton = document.querySelector<HTMLButtonElement>('#save-coordinator-button');

// Rabindra Neupane
function renderPairingLockout() {
    const lockoutMessage = document.getElementById('pairing-lockout');
    const clientSelected = clientMode?.checked ?? false;
    const remainingSeconds = Math.max(0, Math.ceil((pairingBlockedUntil - Date.now()) / 1000));
    const blocked = clientSelected && remainingSeconds > 0;
    if (!lockoutMessage) return;

    if (pairingCodeInput) pairingCodeInput.disabled = blocked;
    if (saveCoordinatorButton) saveCoordinatorButton.disabled = blocked;
    lockoutMessage.hidden = !blocked;

    if (blocked) {
        const minutes = Math.floor(remainingSeconds / 60);
        const seconds = String(remainingSeconds % 60).padStart(2, '0');
        lockoutMessage.replaceChildren();
        const heading = document.createElement('strong');
        heading.textContent = 'Too many incorrect pairing attempts.';
        const countdown = document.createElement('span');
        countdown.textContent = ` Try again in ${minutes}:${seconds}`;
        lockoutMessage.append(heading, countdown);
        return;
    }

    if (pairingBlockedUntil > 0 && remainingSeconds === 0) pairingBlockedUntil = 0;
    lockoutMessage.replaceChildren();
}

// Rabindra Neupane
function renderRegistrationRetryCountdown() {
    const retryMessage = document.getElementById('registration-retry-message');
    if (!retryMessage || pairingBlockedUntil > Date.now() || registrationRetryUntil <= 0) return;
    const remainingSeconds = Math.max(0, Math.ceil((registrationRetryUntil - Date.now()) / 1000));
    retryMessage.textContent = remainingSeconds > 0
        ? `Registration will retry automatically in ${remainingSeconds} ${remainingSeconds === 1 ? 'second' : 'seconds'}.`
        : 'Registration retrying now...';
}

// Rabindra Neupane
function showConnectionHelp(error: unknown) {
    const connectionHelp = document.getElementById('connection-help');
    if (!connectionHelp) return;
    connectionHelp.replaceChildren();
    const details = document.createElement('details');
    const summary = document.createElement('summary');
    summary.textContent = 'Technical details';
    const technicalError = document.createElement('pre');
    technicalError.textContent = String(error ?? 'No additional details.');
    details.append(summary, technicalError);
    connectionHelp.append(details);
}

// Rabindra Neupane
function showPendingRole(coordinator: boolean) {
    if (!registrationSettingsEdited) return;
    const statusContainer = document.getElementById('registration-status');
    if (!statusContainer) return;

    const selectedRole = coordinator ? 'Coordinator' : 'Client';
    const pendingStatus = coordinator
        ? 'Not started — click Start Coordinator'
        : 'Not connected — enter the pairing code and click Connect';
    appendDetailRows(statusContainer, [
        ['Role', selectedRole],
        ['Device name', ownDeviceName || 'Unknown device'],
        ['Coordinator', coordinator ? (ownDeviceAddress || 'Not started') : (coordinatorAddress?.value.trim() || 'Not selected')],
        ['Status', pendingStatus],
        ['Device ID', ownDeviceID || 'Not assigned']
    ]);
}

// Rabindra Neupane
function updateCoordinatorSecurityControls(coordinator: boolean) {
    const clientControls = document.getElementById('client-connection-controls');
    const coordinatorControls = document.getElementById('coordinator-pairing-controls');
    const coordinatorStarted = coordinator && ownDeviceIsCoordinator && !registrationSettingsEdited;
    if (clientControls) clientControls.hidden = coordinator;
    if (coordinatorControls) coordinatorControls.hidden = !coordinatorStarted;
    if (coordinatorMode) coordinatorMode.checked = coordinator;
    if (clientMode) clientMode.checked = !coordinator;
    if (coordinatorAddress) coordinatorAddress.disabled = coordinator;
    if (saveCoordinatorButton) {
        saveCoordinatorButton.textContent = coordinator ? 'Start Coordinator' : 'Connect';
        saveCoordinatorButton.hidden = coordinatorStarted;
        if (coordinator && coordinatorControls) coordinatorControls.before(saveCoordinatorButton);
        if (!coordinator && clientControls) clientControls.after(saveCoordinatorButton);
    }
    showPendingRole(coordinator);
}

// Rabindra Neupane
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
    const minutes = Math.floor(remainingSeconds / 60);
    const seconds = String(remainingSeconds % 60).padStart(2, '0');
    pairingCodeDisplay.textContent = activePairingCode.replace(/(\d{3})(\d{3})/, '$1 $2');
    pairingCountdown.textContent = `${minutes}:${seconds} remaining`;
}

// Rabindra Neupane
async function refreshPairingStatus() {
    const pairingCodeDisplay = document.getElementById('pairing-code-display');
    const pairingCountdown = document.getElementById('pairing-countdown');
    if (!pairingCodeDisplay || !pairingCountdown) return;
    try {
        const status = await GetCoordinatorPairingStatus();
        if (!status.active) {
            activePairingCode = '';
            pairingExpiresAt = 0;
            pairingCodeDisplay.textContent = 'Pairing closed';
            pairingCountdown.textContent = 'Create a code when the client is ready.';
            return;
        }
        activePairingCode = status.code ?? '';
        pairingExpiresAt = status.expiresAt ? new Date(status.expiresAt).getTime() : 0;
        renderPairingCountdown();
    } catch (error) {
        pairingCodeDisplay.textContent = 'Pairing unavailable';
        pairingCountdown.textContent = friendlyConnectionError(error);
    }
}

coordinatorMode?.addEventListener('change', () => {
    registrationSettingsEdited = true;
    updateCoordinatorSecurityControls(coordinatorMode.checked);
});
clientMode?.addEventListener('change', () => {
    registrationSettingsEdited = true;
    if (clientMode.checked && coordinatorAddress) coordinatorAddress.value = '';
    updateCoordinatorSecurityControls(!clientMode.checked);
});
coordinatorAddress?.addEventListener('input', () => {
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
        await ConfigureCoordinator(coordinatorMode?.checked ?? false, coordinatorAddress?.value ?? '', pairingCodeInput?.value ?? '');
        registrationSettingsEdited = false;
        showingDiscovery = false;
        const searchResults = document.getElementById('coordinator-search-results');
        if (searchResults) searchResults.replaceChildren();
        await refreshRegistration();
    } catch (error) {
        const status = document.getElementById('registration-status');
        if (status) status.textContent = friendlyConnectionError(error);
        showConnectionHelp(error);
    } finally {
        saveCoordinatorButton.disabled = false;
        renderPairingLockout();
    }
});

startPairingButton?.addEventListener('click', async () => {
    const originalLabel = startPairingButton.textContent;
    startPairingButton.disabled = true;
    startPairingButton.textContent = 'Creating code...';
    try {
        await StartCoordinatorPairing();
        await refreshPairingStatus();
    } catch (error) {
        const pairingCodeDisplay = document.getElementById('pairing-code-display');
        const pairingCountdown = document.getElementById('pairing-countdown');
        if (pairingCodeDisplay) pairingCodeDisplay.textContent = 'Cannot create code';
        if (pairingCountdown) pairingCountdown.textContent = friendlyConnectionError(error);
    } finally {
        startPairingButton.disabled = false;
        startPairingButton.textContent = originalLabel;
    }
});

document.getElementById('registered-devices-button')?.addEventListener('click', async () => {
    const refreshButton = document.querySelector<HTMLButtonElement>('#registered-devices-button');
    const refreshLabel = refreshButton?.querySelector<HTMLElement>('.refresh-label');
    const devicesContainer = document.getElementById('connected-devices');
    const refreshStatus = document.getElementById('registered-devices-status');
    if (refreshButton) {
        refreshButton.disabled = true;
        refreshButton.classList.add('is-refreshing');
    }
    if (refreshLabel) refreshLabel.textContent = 'Refreshing...';
    if (refreshStatus) refreshStatus.textContent = '· Checking coordinator...';
    devicesContainer?.classList.add('is-refreshing');

    showingDiscovery = false;
    const searchResults = document.getElementById('coordinator-search-results');
    if (searchResults) searchResults.replaceChildren();

    const startedAt = Date.now();
    try {
        if (hasWailsGo()) {
            const status = await GetRegistrationStatus();
            const label = document.getElementById('registration-status');
            if (label) renderRegistrationStatus(label, status);
            if (!status.configured || !status.registered) {
                renderDevices([]);
            } else {
                const devices = await GetRegisteredDevices();
                renderDevices(devices);
            }
        }
        const elapsed = Date.now() - startedAt;
        if (elapsed < 350) {
            await new Promise(resolve => window.setTimeout(resolve, 350 - elapsed));
        }
        if (refreshStatus) {
            refreshStatus.textContent = `· Updated ${new Date().toLocaleTimeString([], { hour: 'numeric', minute: '2-digit', second: '2-digit' })}`;
        }
    } catch (error) {
        if (refreshStatus) refreshStatus.textContent = `· Refresh failed: ${friendlyConnectionError(error)}`;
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
function setTransferBusy(busy: boolean) {
    transferInProgress = busy;
    for (const id of ['sync-now-button', 'send-whole-file-button', 'pull-file-button', 'reconstruct-file-button']) {
        const button = document.querySelector<HTMLButtonElement>(`#${id}`);
        if (button) button.disabled = busy;
    }
}

const autoSyncCheckbox = document.querySelector<HTMLInputElement>('#auto-sync-toggle');
const chunkSizeReadout = document.getElementById('chunk-size-readout');
const chunkPills = Array.from(document.querySelectorAll<HTMLButtonElement>('#chunk-size-pills .chunk-pill'));
const pullFileButton = document.querySelector<HTMLButtonElement>('#pull-file-button');
const reconstructFileButton = document.querySelector<HTMLButtonElement>('#reconstruct-file-button');

function updateChunkSizeDisplay(chunkSizeBytes: number) {
    if (chunkSizeReadout) chunkSizeReadout.textContent = `Chunk: ${Math.round(chunkSizeBytes / 1024)} KiB`;
    chunkPills.forEach(pill => {
        pill.classList.toggle('is-active', Number(pill.dataset.chunkSize) === chunkSizeBytes);
    });
}

async function applyChunkSize(size: number) {
    try {
        await SetChunkSize(size);
        updateChunkSizeDisplay(size);
        if (recentFileActivity) recentFileActivity.textContent = `Fixed chunk size set to ${size} bytes (${Math.round(size / 1024)} KiB).`;
    } catch (error) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot update chunk size: ${error}`;
    }
}

async function syncAutoSyncSetting() {
    if (!autoSyncCheckbox) return;
    const target = selectedDeviceID === '__all__' ? 'all' : (selectedDeviceAddress ?? '');
    try {
        await SetAutoSync(autoSyncCheckbox.checked, target);
    } catch (error) {
        if (recentFileActivity) recentFileActivity.textContent = `Could not update auto-sync: ${error}`;
    }
}

autoSyncCheckbox?.addEventListener('change', () => { void syncAutoSyncSetting(); });
chunkPills.forEach(pill => {
    pill.addEventListener('click', () => { void applyChunkSize(Number(pill.dataset.chunkSize)); });
});

void (async () => {
    if (!hasWailsGo()) return;
    try {
        const [activeChunkSize, autoSync] = await Promise.all([GetChunkSize(), GetAutoSync()]);
        updateChunkSizeDisplay(activeChunkSize);
        if (autoSyncCheckbox) autoSyncCheckbox.checked = autoSync;
    } catch {
        // Ignore startup sync while backend warms up.
    }
})();

// Rabindra Neupane
const syncNowButton = document.querySelector<HTMLButtonElement>('#sync-now-button');
const wholeFileButton = document.querySelector<HTMLButtonElement>('#send-whole-file-button');

async function transferSelectedFiles(wholeFile: boolean) {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0 || !selectedDeviceAddress) {
        if (recentFileActivity) recentFileActivity.textContent = 'Please select files and an online device first.';
        return;
    }

    let targets: { id: string; name: string; address: string }[] = [];
    try {
        const registeredDevices = await GetRegisteredDevices();
        if (selectedDeviceID === '__all__') {
            targets = registeredDevices
                .filter(device => device.online && device.id !== ownDeviceID)
                .map(device => ({ id: device.id, name: device.name || device.id, address: listedDeviceAddress(device) }));
            if (targets.length === 0) {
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
            targets = [{ id: selectedDevice.id, name: selectedDevice.name || selectedDevice.id, address: listedDeviceAddress(selectedDevice) }];
        } else {
            targets = [{ id: '', name: selectedDeviceAddress, address: selectedDeviceAddress }];
        }
    } catch (error) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot verify the selected device: ${friendlyConnectionError(error)}`;
        return;
    }

    const names = [...selectedFileNames];
    const button = wholeFile ? wholeFileButton : syncNowButton;
    const labelEl = button?.querySelector<HTMLElement>('.btn-label');
    const originalLabel = labelEl?.textContent ?? button?.textContent ?? '';
    const outcomes: string[] = [];
    const technicalErrors: string[] = [];
    if (transferErrorDetails) transferErrorDetails.hidden = true;
    if (transferErrorText) transferErrorText.textContent = '';
    setTransferBusy(true);
    if (labelEl) labelEl.textContent = wholeFile ? 'Sending whole file...' : 'Syncing...';
    try {
        for (const target of targets) {
            const prefix = targets.length > 1 ? `[${target.name}] ` : '';
            for (const [index, name] of names.entries()) {
                if (recentFileActivity) recentFileActivity.textContent = [...outcomes, `${prefix}${index + 1}/${names.length}: ${wholeFile ? 'Sending' : 'Syncing'} ${name}...`].join('\n');
                try {
                    const result = wholeFile ? await SendFile(target.address, name) : await SyncFile(target.address, name);
                    if (result.keepLocal) {
                        outcomes.push(`${prefix}${name}: receiver kept its newer version. Use "Pull Selected from Peer" to fetch it.`);
                    } else if (result.conflictFile) {
                        outcomes.push(`${prefix}Conflict for ${name}. Receiver kept its file; incoming copy: ${result.conflictFile}`);
                    } else {
                        const details = wholeFile ? 'Whole file verified on receiver.'
                            : `Verified on receiver. Sent ${result.chunksSent} of ${result.totalChunks} chunks (${result.chunkBytesSent} bytes of chunk data; excludes metadata and HTTP overhead).`;
                        outcomes.push(`${prefix}${name}: ${details}${result.baseUpdated ? '' : ' Local file changed during transfer; latest edits are not confirmed synced.'}`);
                    }
                } catch (error) {
                    outcomes.push(`${prefix}Failed to ${wholeFile ? 'send' : 'sync'} ${name}: ${friendlyTransferError(error)}`);
                    technicalErrors.push(`${prefix}${name}: ${String(error ?? 'Unknown transfer error')}`);
                }
            }
        }
        await refreshSyncedFiles();
    } finally {
        setTransferBusy(false);
        if (labelEl) labelEl.textContent = originalLabel;
        if (recentFileActivity) recentFileActivity.textContent = outcomes.join('\n');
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
    const outcomes: string[] = [];
    try {
        for (const name of selectedFileNames) {
            try {
                const res = await PullFile(selectedDeviceAddress, name);
                if (res.keepLocal) outcomes.push(`Pull ${name}: local version is already newer.`);
                else if (res.conflictFile) outcomes.push(`Pull ${name}: conflict preserved at ${res.conflictFile}.`);
                else outcomes.push(`Pulled ${name}: fetched ${res.chunksSent}/${res.totalChunks} chunks (${res.chunkBytesSent} bytes).`);
            } catch (error) {
                outcomes.push(`Pull ${name} failed: ${friendlyTransferError(error)}`);
            }
        }
        await refreshSyncedFiles();
    } finally {
        setTransferBusy(false);
        if (recentFileActivity) recentFileActivity.textContent = outcomes.join('\n');
    }
});

reconstructFileButton?.addEventListener('click', async () => {
    if (transferInProgress) return;
    if (selectedFileNames.size === 0) {
        if (recentFileActivity) recentFileActivity.textContent = 'Select file(s) to reconstruct and verify.';
        return;
    }
    setTransferBusy(true);
    const outcomes: string[] = [];
    try {
        for (const name of selectedFileNames) {
            try {
                await ReconstructFile(name);
                outcomes.push(`Reconstructed and verified ${name} in Reconstructed Files.`);
            } catch (error) {
                outcomes.push(`Reconstruct ${name} failed: ${error}`);
            }
        }
    } finally {
        setTransferBusy(false);
        if (recentFileActivity) recentFileActivity.textContent = outcomes.join('\n');
    }
});

syncNowButton?.addEventListener('click', () => { void transferSelectedFiles(false); });
wholeFileButton?.addEventListener('click', () => { void transferSelectedFiles(true); });

// Rabindra Neupane
// File picker implementation: Nisham Karki. Working-folder selection: Rabindra Neupane.
const selectFileButton = document.querySelector<HTMLButtonElement>('#select-file-button');
let fileListRefreshing = false;
let fileListSignature = '';

function sizeFileList() {
    const viewport = document.querySelector<HTMLElement>('.file-table-scroll');
    const table = document.querySelector<HTMLTableElement>('.file-table');
    if (!viewport || !table) return;
    const rows = table.tBodies[0]?.rows;
    if (!rows?.length) return;
    const lastVisibleRow = rows[Math.min(6, rows.length) - 1];
    const height = lastVisibleRow.getBoundingClientRect().bottom - table.getBoundingClientRect().top;
    viewport.style.maxHeight = `${Math.ceil(height)}px`;
}

const fileTableObserver = new ResizeObserver(sizeFileList);
const fileTable = document.querySelector('.file-table');
if (fileTable) fileTableObserver.observe(fileTable);
window.addEventListener('beforeunload', () => fileTableObserver.disconnect());

// Rabindra Neupane
function updateFileSelection() {
    const label = document.getElementById('selected-files');
    if (label) label.textContent = selectedFileNames.size
        ? `${selectionSource} (${selectedFileNames.size} selected): ${[...selectedFileNames].join(', ')}`
        : 'No files selected';
    document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]').forEach(input => {
        input.checked = selectedFileNames.has(input.value);
        input.closest('tr')?.classList.toggle('selected-file', input.checked);
    });
    const count = document.getElementById('selected-file-count');
    if (count) count.textContent = `${selectedFileNames.size} file${selectedFileNames.size === 1 ? '' : 's'} selected`;
    const checkboxes = Array.from(document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]'));
    const selectAll = document.querySelector<HTMLInputElement>('#select-all-files');
    if (selectAll) {
        selectAll.checked = checkboxes.length > 0 && checkboxes.every(input => input.checked);
        selectAll.indeterminate = selectedFileNames.size > 0 && !selectAll.checked;
    }
}

function formatFileSize(size: number): string {
    if (size < 1024) return `${size} B`;
    if (size < 1024 * 1024) return `${(size / 1024).toFixed(size < 10 * 1024 ? 1 : 0)} KB`;
    return `${(size / (1024 * 1024)).toFixed(1)} MB`;
}

function formatModifiedTime(value: string): string {
    const time = new Date(value);
    return Number.isNaN(time.getTime()) ? value : time.toLocaleString();
}

// Rabindra Neupane
async function refreshSyncedFiles() {
    if (!hasWailsGo()) return;
    if (fileListRefreshing) return;
    fileListRefreshing = true;
    const status = document.getElementById('file-list-status');
    try {
        const [files, statuses] = await Promise.all([
            ListSyncedFiles(),
            GetFileSyncStatuses().catch(() => ({} as Record<string, string>))
        ]);
        for (const name of selectedFileNames) {
            if (!files.some(file => file.name === name)) selectedFileNames.delete(name);
        }
        updateFileSelection();
        const signature = JSON.stringify({ files, statuses });
        if (signature !== fileListSignature) {
            const body = document.getElementById('synced-file-list');
            if (!body) return;
            body.replaceChildren();
            for (const file of files) {
                const row = document.createElement('tr');
                const checkboxCell = document.createElement('td');
                const nameCell = document.createElement('td');
                const radio = document.createElement('input');
                radio.type = 'checkbox';
                radio.name = 'sync-file';
                radio.value = file.name;
                radio.checked = selectedFileNames.has(file.name);
                row.classList.toggle('selected-file', radio.checked);
                const toggleSelection = (checked: boolean) => {
                    if (checked) selectedFileNames.add(file.name);
                    else selectedFileNames.delete(file.name);
                    selectionSource = 'Synced Files';
                    updateFileSelection();
                };
                radio.addEventListener('change', () => {
                    toggleSelection(radio.checked);
                });
                for (const clickableCell of [checkboxCell, nameCell]) {
                    clickableCell.addEventListener('click', event => {
                        if (event.target === radio) return;
                        toggleSelection(!selectedFileNames.has(file.name));
                    });
                }
                checkboxCell.appendChild(radio);
                nameCell.textContent = file.name;
                row.appendChild(checkboxCell);
                row.appendChild(nameCell);
                const syncStatus = statuses[file.name] || 'Local only';
                for (const [colIdx, text] of [syncStatus, formatFileSize(file.size), formatModifiedTime(file.modified)].entries()) {
                    const cell = document.createElement('td');
                    if (colIdx === 0) {
                        const badge = document.createElement('span');
                        badge.className = `status-pill file-status-${syncStatus.toLowerCase().replace(/\s+/g, '-')}`;
                        badge.textContent = text;
                        cell.appendChild(badge);
                    } else {
                        cell.textContent = text;
                    }
                    row.appendChild(cell);
                }
                body.appendChild(row);
            }
            sizeFileList();
            fileListSignature = signature;
        }
        const tableScroll = document.getElementById('file-table-scroll');
        const emptyState = document.getElementById('file-empty-state');
        if (tableScroll) tableScroll.hidden = files.length === 0;
        if (emptyState) emptyState.hidden = files.length > 0;
        if (status) status.textContent = files.length ? `${files.length} file(s) available` : '0 files in Synced Files';
    } catch (error) {
        if (status) status.textContent = `Cannot load Synced Files: ${error}`;
    } finally {
        fileListRefreshing = false;
    }
}

async function addFilesToWorkspace(clickedButton = selectFileButton) {
    if (!clickedButton) return;
    const textSpan = clickedButton.querySelector('span:last-child');
    const originalLabel = textSpan?.textContent ?? 'Add Files';
    clickedButton.disabled = true;
    if (textSpan) textSpan.textContent = 'Adding...';
    try {
        const result = await AddFiles();
        await refreshSyncedFiles();
        if (result.names.length) {
            selectedFileNames.clear();
            result.names.forEach(name => selectedFileNames.add(name));
            selectionSource = 'File picker — Synced Files';
            updateFileSelection();
        }
        if (result.errors.length && recentFileActivity) recentFileActivity.textContent = result.errors.join('\n');
    } catch (error) {
        if (recentFileActivity) recentFileActivity.textContent = `Cannot add file: ${error}`;
    } finally {
        clickedButton.disabled = false;
        if (textSpan) textSpan.textContent = originalLabel;
    }
}
selectFileButton?.addEventListener('click', () => { void addFilesToWorkspace(); });
document.getElementById('empty-add-files')?.addEventListener('click', event => {
    void addFilesToWorkspace(event.currentTarget as HTMLButtonElement);
});
document.getElementById('select-all-files')?.addEventListener('change', event => {
    const checked = (event.currentTarget as HTMLInputElement).checked;
    document.querySelectorAll<HTMLInputElement>('#synced-file-list input[type="checkbox"]').forEach(input => {
        if (checked) selectedFileNames.add(input.value);
        else selectedFileNames.delete(input.value);
    });
    selectionSource = 'Synced Files';
    updateFileSelection();
});

// Rabindra Neupane
void refreshSyncedFiles();
const fileListTimer = window.setInterval(() => { void refreshSyncedFiles(); }, 2000);
window.addEventListener('beforeunload', () => window.clearInterval(fileListTimer));

///// Nisham Karki
let recentActivites: string[] = [];

if (hasWailsRuntime()) {
    EventsOn('file-change', (modifiedFile: string) => {
        void refreshSyncedFiles();
        recentActivites.unshift(modifiedFile);
        recentActivites = recentActivites.slice(0, 5);
        if (recentFileActivity && !transferInProgress) {
            recentFileActivity.textContent = recentActivites.join('\n');
        }
    });

    EventsOn('auto-sync-result', (message: string) => {
        void refreshSyncedFiles();
        recentActivites.unshift(message);
        recentActivites = recentActivites.slice(0, 5);
        if (recentFileActivity && !transferInProgress) {
            recentFileActivity.textContent = recentActivites.join('\n');
        }
    });
}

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
