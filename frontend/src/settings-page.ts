// Author: Santosh Tripathee

/*
 * Settings overlay controller for FileSync.
 * Routes category navigation between Sync & Chunking, Folders, Archive,
 * Device & Network, Activity History, and System Logs views.
 */

import {
    GetArchiveSettings,
    GetAutoSync,
    GetChunkSize,
    GetRegistrationStatus,
    GetWorkspaceFolders,
    OpenWorkspaceFolder,
    SaveArchiveSettings,
    SetAutoSync,
    SetChunkSize,
} from '../wailsjs/go/main/App';
import {
    Archive,
    ArrowLeft,
    Clock,
    Copy,
    createLucideIcon,
    Folder,
    Lock,
    Network,
    ScrollText,
    SlidersHorizontal,
    Terminal,
} from './icons';
import {
    clearActivityFeedEntries,
    clearSystemLogEntries,
    renderActivityEntriesInto,
    renderSystemLogEntriesInto,
    subscribeActivityFeed,
    subscribeSystemLogs,
    type SystemLogLevel,
} from './monitoring-store';

import './settings-page.css';

// Retention duration choices aligned with the Go archive settings backend.
const retentionPeriodOptions = [
    { value: 'off', label: 'Off' },
    { value: '15', label: '15 days' },
    { value: '30', label: '30 days' },
    { value: '45', label: '45 days' },
];

// Supported fixed chunk-size options in bytes.
const blockSizeOptions = [
    { value: 1024, label: '1 KiB' },
    { value: 4096, label: '4 KiB (Default)' },
    { value: 16384, label: '16 KiB' },
    { value: 65536, label: '64 KiB' },
    { value: 262144, label: '256 KiB' },
];

// Ordered category definitions for the left navigation rail.
const categoryTabCatalog = [
    { id: 'sync', title: 'Sync & Chunking', icon: SlidersHorizontal, render: buildSyncSection },
    { id: 'folders', title: 'Folders', icon: Folder, render: buildFoldersSection },
    { id: 'archive', title: 'Archive', icon: Archive, render: buildArchiveSection },
    { id: 'device', title: 'Device & Network', icon: Network, render: buildDeviceSection },
    { id: 'activity', title: 'Activity History', icon: ScrollText, render: buildActivitySection },
    { id: 'logs', title: 'System Logs', icon: Terminal, render: buildLogsSection },
];

// Shared overlay references, active category state, and subscription cleanup.
let sidebarSettingsBtn: HTMLButtonElement | null = null;
let settingsOverlayNode: HTMLDivElement | null = null;
let activeCategoryId = categoryTabCatalog[0].id;
let saveFeedbackTimer: number | undefined;
let detachActiveListener: (() => void) | null = null;

/**
 * Verify that Wails Go bindings are mounted on the window object.
 */
function backendBridgeReady(): boolean {
    return Boolean((window as { go?: unknown }).go);
}

/**
 * Construct the Settings overlay, bind the sidebar trigger button, and
 * register Escape-key dismissal.
 */
export function setupSettingsPage() {
    sidebarSettingsBtn = document.querySelector<HTMLButtonElement>('#settings-button');
    sidebarSettingsBtn?.addEventListener('click', displaySettingsView);

    // Build the full-screen settings shell and append it to document.body.
    settingsOverlayNode = document.createElement('div');
    settingsOverlayNode.id = 'settings-page';
    settingsOverlayNode.className = 'settings-page';
    settingsOverlayNode.hidden = true;
    settingsOverlayNode.innerHTML = `
        <header class="settings-top">
            <button id="settings-back" class="settings-back" type="button" aria-label="Back to workspace"></button>
            <span>Settings</span>
        </header>
        <div class="settings-body">
            <nav id="settings-nav" class="settings-nav" aria-label="Settings groups"></nav>
            <main id="settings-content" class="settings-content"></main>
        </div>`;
    settingsOverlayNode.querySelector('#settings-back')?.appendChild(createLucideIcon(ArrowLeft, { size: 16 }));
    document.body.appendChild(settingsOverlayNode);

    // Wire back button click and Escape key handling.
    document.getElementById('settings-back')?.addEventListener('click', dismissSettingsView);
    document.addEventListener('keydown', (keyboardEvtObj) => {
        if (keyboardEvtObj.key === 'Escape' && settingsOverlayNode && !settingsOverlayNode.hidden) {
            dismissSettingsView();
        }
    });
}

/**
 * Open the Settings overlay and render the last active category.
 */
function displaySettingsView() {
    if (!settingsOverlayNode) return;
    settingsOverlayNode.hidden = false;
    rebuildCategoryTabs();
    void activateCategoryView(activeCategoryId);
    document.getElementById('settings-back')?.focus();
}

/**
 * Close the Settings overlay and detach any active monitoring listener.
 */
function dismissSettingsView() {
    detachActiveListener?.();
    detachActiveListener = null;
    if (settingsOverlayNode) settingsOverlayNode.hidden = true;
    sidebarSettingsBtn?.focus();
}

/**
 * Rebuild the left-hand category navigation list with active selection styling.
 */
function rebuildCategoryTabs() {
    const navRailElement = document.getElementById('settings-nav');
    if (!navRailElement) return;
    navRailElement.replaceChildren();

    for (const categorySpecItem of categoryTabCatalog) {
        const navTabButton = document.createElement('button');
        navTabButton.type = 'button';
        navTabButton.className = 'settings-nav-item';
        navTabButton.classList.toggle('selected', categorySpecItem.id === activeCategoryId);

        // Build icon slot and text label for the category button.
        const tabIconContainer = document.createElement('span');
        tabIconContainer.className = 'settings-icon';
        tabIconContainer.appendChild(createLucideIcon(categorySpecItem.icon, { size: 16 }));
        const tabTextLabel = document.createElement('span');
        tabTextLabel.textContent = categorySpecItem.title;
        navTabButton.append(tabIconContainer, tabTextLabel);

        navTabButton.addEventListener('click', () => {
            activeCategoryId = categorySpecItem.id;
            rebuildCategoryTabs();
            void activateCategoryView(categorySpecItem.id);
        });
        navRailElement.appendChild(navTabButton);
    }
}

/**
 * Clear previous subscriptions and render the requested settings category.
 */
async function activateCategoryView(targetCategoryId: string) {
    detachActiveListener?.();
    detachActiveListener = null;

    const mainContentPane = document.getElementById('settings-content');
    const matchedCategorySpec = categoryTabCatalog.find((tabItem) => tabItem.id === targetCategoryId);
    if (!mainContentPane || !matchedCategorySpec) return;

    // Reset the pane and render the category heading before its body.
    mainContentPane.replaceChildren();
    const categoryHeadingEl = document.createElement('h1');
    categoryHeadingEl.textContent = matchedCategorySpec.title;
    mainContentPane.appendChild(categoryHeadingEl);
    await matchedCategorySpec.render(mainContentPane);
}

/**
 * Format a folder byte count into B, KB, MB, or GB units.
 */
function formatFolderSize(rawByteSize: number): string {
    const oneKilobyte = 1024;
    const oneMegabyte = oneKilobyte * 1024;
    const oneGigabyte = oneMegabyte * 1024;
    if (rawByteSize < oneKilobyte) return `${rawByteSize} B`;
    if (rawByteSize < oneMegabyte) return `${(rawByteSize / oneKilobyte).toFixed(rawByteSize < 10 * oneKilobyte ? 1 : 0)} KB`;
    if (rawByteSize < oneGigabyte) return `${(rawByteSize / oneMegabyte).toFixed(1)} MB`;
    return `${(rawByteSize / oneGigabyte).toFixed(2)} GB`;
}

/**
 * Render the Sync & Chunking preferences and bind immediate Go persistence.
 */
async function buildSyncSection(mainContentPane: HTMLElement) {
    const chunkSizeRow = document.createElement('div');
    chunkSizeRow.className = 'settings-row';
    chunkSizeRow.innerHTML = `
        <span class="settings-icon" data-slot="chunk"></span>
        <div class="settings-row-text">
            <label for="settings-chunk-size">Default fixed chunk size</label>
            <p>Block size used when splitting files for incremental sync</p>
        </div>
        <span id="settings-sync-saved" class="settings-saved" role="status"></span>
        <select id="settings-chunk-size">
            ${blockSizeOptions.map((sizeChoice) => `<option value="${sizeChoice.value}">${sizeChoice.label}</option>`).join('')}
        </select>`;
    chunkSizeRow.querySelector('[data-slot="chunk"]')?.appendChild(createLucideIcon(SlidersHorizontal, { size: 16 }));

    const autoSyncRow = document.createElement('div');
    autoSyncRow.className = 'settings-row';
    autoSyncRow.innerHTML = `
        <span class="settings-icon" data-slot="autosync"></span>
        <div class="settings-row-text">
            <label for="settings-auto-sync">Auto-sync on file change</label>
            <p>Automatically push modified files to online peers</p>
        </div>
        <input id="settings-auto-sync" type="checkbox">`;
    autoSyncRow.querySelector('[data-slot="autosync"]')?.appendChild(createLucideIcon(Clock, { size: 16 }));

    mainContentPane.append(chunkSizeRow, autoSyncRow);
    const chunkSelectEl = chunkSizeRow.querySelector<HTMLSelectElement>('#settings-chunk-size');
    const autoSyncToggleEl = autoSyncRow.querySelector<HTMLInputElement>('#settings-auto-sync');
    const syncStatusSpan = chunkSizeRow.querySelector<HTMLElement>('#settings-sync-saved');

    const reportSyncFeedback = (feedbackTextStr: string, isFailureState: boolean) => {
        if (!syncStatusSpan) return;
        syncStatusSpan.textContent = feedbackTextStr;
        syncStatusSpan.classList.toggle('settings-saved-error', isFailureState);
        window.clearTimeout(saveFeedbackTimer);
        if (!isFailureState) {
            saveFeedbackTimer = window.setTimeout(() => { syncStatusSpan.textContent = ''; }, 2000);
        }
    };

    if (!backendBridgeReady()) {
        if (chunkSelectEl) chunkSelectEl.value = '4096';
        return;
    }

    // Load saved chunk size and auto-sync preferences concurrently.
    try {
        const [savedBlockSize, savedAutoSync] = await Promise.all([GetChunkSize(), GetAutoSync()]);
        if (chunkSelectEl) chunkSelectEl.value = String(savedBlockSize);
        if (autoSyncToggleEl) autoSyncToggleEl.checked = savedAutoSync;
    } catch (loadSyncErr) {
        reportSyncFeedback(`Cannot load: ${loadSyncErr}`, true);
    }

    // Persist chunk-size and auto-sync changes immediately and notify listeners.
    chunkSelectEl?.addEventListener('change', async () => {
        try {
            await SetChunkSize(Number(chunkSelectEl.value));
            window.dispatchEvent(new CustomEvent('filesync:settings-updated'));
            reportSyncFeedback('Saved', false);
        } catch (saveSyncErr) {
            reportSyncFeedback(`Error: ${saveSyncErr}`, true);
        }
    });

    autoSyncToggleEl?.addEventListener('change', async () => {
        try {
            await SetAutoSync(autoSyncToggleEl.checked, 'all');
            window.dispatchEvent(new CustomEvent('filesync:settings-updated'));
            reportSyncFeedback('Saved', false);
        } catch (saveAutoErr) {
            reportSyncFeedback(`Error: ${saveAutoErr}`, true);
        }
    });
}

/**
 * Render the Workspace Folders list with disk usage and OS folder launchers.
 */
async function buildFoldersSection(mainContentPane: HTMLElement) {
    if (!backendBridgeReady()) {
        const previewNoticeEl = document.createElement('div');
        previewNoticeEl.className = 'settings-row settings-row-info';
        previewNoticeEl.textContent = 'Folder paths are available when running the desktop app.';
        mainContentPane.appendChild(previewNoticeEl);
        return;
    }

    const folderStatusEl = document.createElement('p');
    folderStatusEl.className = 'settings-folder-status';
    folderStatusEl.hidden = true;
    mainContentPane.appendChild(folderStatusEl);

    try {
        const workspaceFolderList = await GetWorkspaceFolders();
        for (const folderEntryItem of workspaceFolderList) {
            const folderRowNode = document.createElement('div');
            folderRowNode.className = 'settings-row';

            const folderIconBox = document.createElement('span');
            folderIconBox.className = 'settings-icon';
            folderIconBox.appendChild(createLucideIcon(Folder, { size: 16 }));

            // Display human-readable folder label alongside its full OS path.
            const folderTextBox = document.createElement('div');
            folderTextBox.className = 'settings-row-text';
            const folderTitleEl = document.createElement('p');
            folderTitleEl.className = 'settings-row-title';
            folderTitleEl.textContent = folderEntryItem.label;
            const folderPathEl = document.createElement('p');
            folderPathEl.className = 'settings-folder-path';
            folderPathEl.textContent = folderEntryItem.path;
            folderPathEl.title = folderEntryItem.path;
            folderTextBox.append(folderTitleEl, folderPathEl);

            const folderSizeBadge = document.createElement('span');
            folderSizeBadge.className = 'settings-folder-size';
            folderSizeBadge.textContent = formatFolderSize(folderEntryItem.sizeBytes ?? 0);

            const launchFolderBtn = document.createElement('button');
            launchFolderBtn.type = 'button';
            launchFolderBtn.className = 'settings-open-button';
            launchFolderBtn.textContent = 'Open Folder';
            launchFolderBtn.addEventListener('click', async () => {
                folderStatusEl.hidden = true;
                launchFolderBtn.disabled = true;
                try {
                    await OpenWorkspaceFolder(folderEntryItem.key);
                } catch (openFolderErr) {
                    folderStatusEl.textContent = `Could not open ${folderEntryItem.label}: ${openFolderErr}`;
                    folderStatusEl.hidden = false;
                } finally {
                    launchFolderBtn.disabled = false;
                }
            });

            folderRowNode.append(folderIconBox, folderTextBox, folderSizeBadge, launchFolderBtn);
            mainContentPane.appendChild(folderRowNode);
        }
    } catch (folderLoadErr) {
        folderStatusEl.textContent = `Cannot load folder paths: ${folderLoadErr}`;
        folderStatusEl.hidden = false;
    }
}

/**
 * Update the inline save status beside the Archive retention selector.
 */
function reportArchiveFeedback(feedbackTextStr: string, isFailureState: boolean) {
    const archiveStatusSpan = document.getElementById('archive-saved');
    if (!archiveStatusSpan) return;
    archiveStatusSpan.textContent = feedbackTextStr;
    archiveStatusSpan.classList.toggle('settings-saved-error', isFailureState);
    window.clearTimeout(saveFeedbackTimer);
    if (!isFailureState) {
        saveFeedbackTimer = window.setTimeout(() => { archiveStatusSpan.textContent = ''; }, 2000);
    }
}

/**
 * Persist the selected Archive auto-delete retention period via Go.
 */
async function persistRetentionSetting(retentionDaysStr: string) {
    if (!backendBridgeReady()) return;
    try {
        await SaveArchiveSettings(retentionDaysStr);
        reportArchiveFeedback('Saved', false);
    } catch (saveArchiveErr) {
        reportArchiveFeedback(`Couldn't save: ${saveArchiveErr}`, true);
    }
}

/**
 * Render the Archive retention preference and minimum lock notice.
 */
async function buildArchiveSection(mainContentPane: HTMLElement) {
    const retentionSettingRow = document.createElement('div');
    retentionSettingRow.className = 'settings-row';
    retentionSettingRow.innerHTML = `
        <span class="settings-icon" data-slot="clock"></span>
        <div class="settings-row-text">
            <label for="archive-auto-delete">Delete archived files automatically</label>
            <p>Removes files from the archive after the chosen time</p>
        </div>
        <span id="archive-saved" class="settings-saved" role="status"></span>
        <select id="archive-auto-delete">
            ${retentionPeriodOptions.map((periodChoice) => `<option value="${periodChoice.value}">${periodChoice.label}</option>`).join('')}
        </select>`;
    retentionSettingRow.querySelector('[data-slot="clock"]')?.appendChild(createLucideIcon(Clock, { size: 16 }));

    const retentionLockRow = document.createElement('div');
    retentionLockRow.className = 'settings-row settings-row-info';
    retentionLockRow.innerHTML = `
        <span class="settings-icon" data-slot="lock"></span>
        <div class="settings-row-text">
            <p class="settings-row-title">Archived files stay locked for at least 15 days</p>
            <p>A shorter period only applies to newly archived files</p>
        </div>`;
    retentionLockRow.querySelector('[data-slot="lock"]')?.appendChild(createLucideIcon(Lock, { size: 16 }));

    mainContentPane.append(retentionSettingRow, retentionLockRow);
    const retentionSelectEl = retentionSettingRow.querySelector<HTMLSelectElement>('#archive-auto-delete');
    if (!backendBridgeReady()) {
        if (retentionSelectEl) retentionSelectEl.value = 'off';
        return;
    }

    try {
        const archiveCfgData = await GetArchiveSettings();
        if (retentionSelectEl) retentionSelectEl.value = archiveCfgData.autoDeleteDays;
    } catch (loadArchiveErr) {
        reportArchiveFeedback(`Cannot load: ${loadArchiveErr}`, true);
    }
    retentionSelectEl?.addEventListener('change', () => { void persistRetentionSetting(retentionSelectEl.value); });
}

/**
 * Render local device identity, role, and coordinator registration details.
 */
async function buildDeviceSection(mainContentPane: HTMLElement) {
    if (!backendBridgeReady()) {
        const previewNoticeEl = document.createElement('div');
        previewNoticeEl.className = 'settings-row settings-row-info';
        previewNoticeEl.textContent = 'Device details are available when running the desktop app.';
        mainContentPane.appendChild(previewNoticeEl);
        return;
    }

    try {
        const regStatusObj = await GetRegistrationStatus();
        const deviceInfoFields: { label: string; value: string; copyable?: boolean }[] = [
            { label: 'Device Name', value: regStatusObj.deviceName || 'Not set', copyable: true },
            { label: 'Device ID', value: regStatusObj.deviceId || 'Not registered', copyable: Boolean(regStatusObj.deviceId) },
            { label: 'Role', value: regStatusObj.coordinator ? 'Coordinator' : 'Client' },
            { label: 'Local Address', value: regStatusObj.localAddress || 'Unavailable', copyable: Boolean(regStatusObj.localAddress) },
            { label: 'Coordinator Address', value: regStatusObj.coordinatorAddress || 'None', copyable: Boolean(regStatusObj.coordinatorAddress) },
            {
                label: 'Registration State',
                value: regStatusObj.registered ? `Connected (${regStatusObj.state || 'registered'})` : (regStatusObj.state || 'Not connected'),
            },
        ];

        for (const fieldEntryItem of deviceInfoFields) {
            const detailRowNode = document.createElement('div');
            detailRowNode.className = 'settings-row';
            const textWrapperDiv = document.createElement('div');
            textWrapperDiv.className = 'settings-row-text';
            const fieldTitleEl = document.createElement('p');
            fieldTitleEl.className = 'settings-row-title';
            fieldTitleEl.textContent = fieldEntryItem.label;
            const fieldValueEl = document.createElement('p');
            fieldValueEl.className = 'settings-folder-path';
            fieldValueEl.textContent = fieldEntryItem.value;
            textWrapperDiv.append(fieldTitleEl, fieldValueEl);
            detailRowNode.appendChild(textWrapperDiv);

            // Attach a one-click clipboard copy button for copyable identifiers.
            if (fieldEntryItem.copyable) {
                const copyValueBtn = document.createElement('button');
                copyValueBtn.type = 'button';
                copyValueBtn.className = 'settings-open-button settings-copy-button';
                copyValueBtn.append(createLucideIcon(Copy, { size: 13 }), document.createTextNode('Copy'));
                copyValueBtn.addEventListener('click', async () => {
                    try {
                        await navigator.clipboard.writeText(fieldEntryItem.value);
                        const buttonLabelNode = copyValueBtn.lastChild;
                        if (buttonLabelNode) buttonLabelNode.textContent = 'Copied';
                        window.setTimeout(() => {
                            if (buttonLabelNode) buttonLabelNode.textContent = 'Copy';
                        }, 1500);
                    } catch {
                        // Ignore clipboard errors when running in restricted contexts.
                    }
                });
                detailRowNode.appendChild(copyValueBtn);
            }
            mainContentPane.appendChild(detailRowNode);
        }
    } catch (deviceLoadErr) {
        const errorNoticeEl = document.createElement('div');
        errorNoticeEl.className = 'settings-row settings-row-info';
        errorNoticeEl.textContent = `Cannot load device details: ${deviceLoadErr}`;
        mainContentPane.appendChild(errorNoticeEl);
    }
}

/**
 * Render the live session Activity History feed and clear control.
 */
async function buildActivitySection(mainContentPane: HTMLElement) {
    const activityShellEl = document.createElement('section');
    activityShellEl.className = 'activity-log-section settings-log-shell';
    activityShellEl.innerHTML = `
        <div class="activity-log-controls">
            <span id="settings-activity-count" class="activity-log-count">0 events</span>
            <button id="settings-clear-activity" class="settings-open-button" type="button">Clear</button>
        </div>
        <div id="settings-activity-list" class="activity-log-list"></div>`;
    mainContentPane.appendChild(activityShellEl);

    const activityListNode = activityShellEl.querySelector<HTMLElement>('#settings-activity-list');
    const activityCountNode = activityShellEl.querySelector<HTMLElement>('#settings-activity-count');
    activityShellEl.querySelector('#settings-clear-activity')?.addEventListener('click', clearActivityFeedEntries);

    const repaintActivityFeed = () => renderActivityEntriesInto(activityListNode, activityCountNode);
    repaintActivityFeed();
    detachActiveListener = subscribeActivityFeed(repaintActivityFeed);
}

/**
 * Render the diagnostic System Logs view with severity filtering.
 */
async function buildLogsSection(mainContentPane: HTMLElement) {
    let selectedSeverityLevel: 'all' | SystemLogLevel = 'all';
    const logsShellEl = document.createElement('section');
    logsShellEl.className = 'system-log-section settings-log-shell';
    logsShellEl.innerHTML = [
        '<div class="activity-log-controls">',
        '<span id="settings-system-log-count" class="activity-log-count">0 entries</span>',
        '<div class="log-filter-group">',
        '<button class="log-filter-btn is-active" data-level="all" type="button">All</button>',
        '<button class="log-filter-btn" data-level="error" type="button">Errors</button>',
        '<button class="log-filter-btn" data-level="warn" type="button">Warnings</button>',
        '<button class="log-filter-btn" data-level="info" type="button">Info</button>',
        '</div>',
        '<button id="settings-clear-system-logs" class="settings-open-button" type="button">Clear</button>',
        '</div>',
        '<div id="settings-system-log-list" class="system-log-list"></div>',
    ].join('');
    mainContentPane.appendChild(logsShellEl);

    const logListNode = logsShellEl.querySelector<HTMLElement>('#settings-system-log-list');
    const logCountNode = logsShellEl.querySelector<HTMLElement>('#settings-system-log-count');
    const repaintSystemLogs = () => renderSystemLogEntriesInto(logListNode, logCountNode, selectedSeverityLevel);

    logsShellEl.querySelector('#settings-clear-system-logs')?.addEventListener('click', clearSystemLogEntries);
    const filterBtnNodes = logsShellEl.querySelectorAll<HTMLButtonElement>('.log-filter-btn');
    filterBtnNodes.forEach((filterBtnEl) => {
        filterBtnEl.addEventListener('click', () => {
            selectedSeverityLevel = (filterBtnEl.dataset.level ?? 'all') as 'all' | SystemLogLevel;
            filterBtnNodes.forEach((candidateBtnEl) => candidateBtnEl.classList.toggle('is-active', candidateBtnEl === filterBtnEl));
            repaintSystemLogs();
        });
    });

    repaintSystemLogs();
    detachActiveListener = subscribeSystemLogs(repaintSystemLogs);
}
