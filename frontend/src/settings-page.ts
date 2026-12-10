// Author: Santosh Tripathee

// The settings dialog routes user preferences and diagnostic views by category.
// Settings saved by Go are refreshed when the dialog reads them again.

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
import { Archive, ArrowLeft, Clock, Copy, Folder, Lock, Network, ScrollText, SlidersHorizontal, Terminal, createLucideIcon } from './icons';
import {
    type SystemLogLevel,
    clearActivityFeedEntries,
    clearSystemLogEntries,
    renderActivityEntriesInto,
    renderSystemLogEntriesInto,
    subscribeActivityFeed,
    subscribeSystemLogs,
} from './monitoring-store';

import './settings-page.css';

// Check whether this view has access to Go settings.
function hasGoBindings(): boolean {
    // Check for the native bridge before loading saved settings.
    return Boolean((window as { go?: unknown }).go);
}

// Archive auto-delete choices. The values match archiveAutoDeleteChoices in archive.go.
const autoDeleteChoices = [
    { value: 'off', label: 'Off' },
    { value: '15', label: '15 days' },
    { value: '30', label: '30 days' },
    { value: '45', label: '45 days' },
];

// The groups in the left list, in order. Each one draws its own page.
const settingsNavigationGroups = [
    { id: 'sync', title: 'Sync & Chunking', icon: SlidersHorizontal, render: renderSyncPage },
    { id: 'folders', title: 'Folders', icon: Folder, render: renderFoldersPage },
    { id: 'archive', title: 'Archive', icon: Archive, render: renderArchivePage },
    { id: 'device', title: 'Device & Network', icon: Network, render: renderDevicePage },
    { id: 'activity', title: 'Activity History', icon: ScrollText, render: renderActivityHistory },
    { id: 'logs', title: 'System Logs', icon: Terminal, render: renderSystemLogs },
];

let openSettingsButton: HTMLButtonElement | null = null;
let settingsPageElement: HTMLDivElement | null = null;
let selectedGroupID = settingsNavigationGroups[0].id;
let settingsSavedTimer: number | undefined;
let cleanupActiveGroup: (() => void) | null = null;

// Called once by main-window.ts, after the main window is on the screen
export function setupSettingsPage() {
    openSettingsButton = document.querySelector<HTMLButtonElement>('#settings-button');
    openSettingsButton?.addEventListener('click', openSettingsPage);

    settingsPageElement = document.createElement('div');
    settingsPageElement.id = 'settings-page';
    settingsPageElement.className = 'settings-page';
    // Update the visibility of the settings page for the current view.
    settingsPageElement.hidden = true;
    settingsPageElement.innerHTML = `
        <header class="settings-top">
            <button id="settings-back" class="settings-back" type="button" aria-label="Back to workspace"></button>
            <span>Settings</span>
        </header>
        <div class="settings-body">
            <nav id="settings-nav" class="settings-nav" aria-label="Settings groups"></nav>
            <main id="settings-content" class="settings-content"></main>
        </div>`;
    settingsPageElement.querySelector('#settings-back')?.appendChild(createLucideIcon(ArrowLeft, { size: 16 }));
    document.body.appendChild(settingsPageElement);

    document.getElementById('settings-back')?.addEventListener('click', closeSettingsPage);

    // Esc works like the back arrow
    document.addEventListener('keydown', (settingsKeyEvent) => {
        // Let Escape return the user to the workspace.
        if (settingsKeyEvent.key === 'Escape' && settingsPageElement && !settingsPageElement.hidden) closeSettingsPage();
    });
}

// Open Settings and restore the last selected group.
function openSettingsPage() {
    // Skip opening until the settings page has been mounted.
    if (!settingsPageElement) return;
    settingsPageElement.hidden = false;
    renderSettingsNavigation();
    void showSettingsGroup(selectedGroupID);
    document.getElementById('settings-back')?.focus();
}

// Close Settings and release its active subscriptions.
function closeSettingsPage() {
    // Stop the current group from receiving updates after Settings closes.
    cleanupActiveGroup?.();
    cleanupActiveGroup = null;
    if (settingsPageElement) settingsPageElement.hidden = true;
    // Move keyboard focus to the open settings button.
    openSettingsButton?.focus();
}

// Left list of groups, with the open one highlighted
function renderSettingsNavigation() {
    // Find the container for the settings tabs.
    const settingsCategoryNavigation = document.getElementById('settings-nav');
    if (!settingsCategoryNavigation) return;
    settingsCategoryNavigation.replaceChildren();
    // Build the settings navigation from the available groups.
    for (const currentSettingsCategory of settingsNavigationGroups) {
        // Build one navigation button per settings group.
        const currentListItem = document.createElement('button');
        currentListItem.type = 'button';
        currentListItem.className = 'settings-nav-item';
        // Reflect the selected state in the control’s styling.
        currentListItem.classList.toggle('selected', currentSettingsCategory.id === selectedGroupID);

        // Create the slot for the group icon.
        const settingsCategoryIconSlot = document.createElement('span');
        settingsCategoryIconSlot.className = 'settings-icon';
        settingsCategoryIconSlot.appendChild(createLucideIcon(currentSettingsCategory.icon, { size: 16 }));

        // Add the group name next to its icon.
        const visibleDisplayLabel = document.createElement('span');
        visibleDisplayLabel.textContent = currentSettingsCategory.title;
        currentListItem.append(settingsCategoryIconSlot, visibleDisplayLabel);
        // Handle click events from the list item.
        currentListItem.addEventListener('click', () => {
            selectedGroupID = currentSettingsCategory.id;
            renderSettingsNavigation();
            void showSettingsGroup(currentSettingsCategory.id);
        });
        // Place the list item inside the settings category navigation.
        settingsCategoryNavigation.appendChild(currentListItem);
    }
}

// Select a group and render its settings.
async function showSettingsGroup(settingsGroupID: string) {
    cleanupActiveGroup?.();
    cleanupActiveGroup = null;
    // Find the shared content area for the selected group.
    const displayContentContainer = document.getElementById('settings-content');
    // Look up the selected group's title and renderer.
    const currentSettingsCategory = settingsNavigationGroups.find(selectedSettingsGroup => selectedSettingsGroup.id === settingsGroupID);
    // Skip rendering when the requested group or its container is missing.
    if (!displayContentContainer || !currentSettingsCategory) return;
    displayContentContainer.replaceChildren();
    // Create the heading for the selected settings group.
    const createElementHeading = document.createElement('h1');
    createElementHeading.textContent = currentSettingsCategory.title;
    displayContentContainer.appendChild(createElementHeading);
    await currentSettingsCategory.render(displayContentContainer);
}

// Show the current session's activity feed.
async function renderActivityHistory(displayContentContainer: HTMLElement) {
    // Create the section that holds the history and its controls.
    const createElementShell = document.createElement('section');
    createElementShell.className = 'activity-log-section settings-log-shell';
    createElementShell.innerHTML = `
        <div class="activity-log-controls">
            <span id="settings-activity-count" class="activity-log-count">0 events</span>
            <button id="settings-clear-activity" class="settings-open-button" type="button">Clear</button>
        </div>
        <div id="settings-activity-list" class="activity-log-list"></div>`;
    displayContentContainer.appendChild(createElementShell);

    // Find the element that will display activity rows.
    const querySelectorList = createElementShell.querySelector<HTMLElement>('#settings-activity-list');
    // Find the label that shows the activity count.
    const settingsCountLabel = createElementShell.querySelector<HTMLElement>('#settings-activity-count');
    createElementShell.querySelector('#settings-clear-activity')?.addEventListener('click', clearActivityFeedEntries);

    // Redraw the history whenever its entries change.
    const activityHistoryRender = () => renderActivityEntriesInto(querySelectorList, settingsCountLabel);
    activityHistoryRender();
    cleanupActiveGroup = subscribeActivityFeed(activityHistoryRender);
}

// Show diagnostic entries with severity filters.
async function renderSystemLogs(displayContentContainer: HTMLElement) {
    let settingsFilterLevel: 'all' | SystemLogLevel = 'all';
    const currentWorkspacePanel = document.createElement('section');
    currentWorkspacePanel.className = 'system-log-section settings-log-shell';
    currentWorkspacePanel.innerHTML = [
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
    // Place the workspace panel inside the display content.
    displayContentContainer.appendChild(currentWorkspacePanel);

    const systemLogListElement = currentWorkspacePanel.querySelector<HTMLElement>('#settings-system-log-list');
    const systemLogCountElement = currentWorkspacePanel.querySelector<HTMLElement>('#settings-system-log-count');
    const systemLogsRedraw = () => renderSystemLogEntriesInto(systemLogListElement, systemLogCountElement, settingsFilterLevel);

    currentWorkspacePanel.querySelector('#settings-clear-system-logs')?.addEventListener('click', clearSystemLogEntries);
    // Collect the system log filter buttons for shared view updates.
    const systemLogFilterButtons = currentWorkspacePanel.querySelectorAll<HTMLButtonElement>('.log-filter-btn');
    systemLogFilterButtons.forEach(systemLogsBtn => {
        systemLogsBtn.addEventListener('click', () => {
            settingsFilterLevel = (systemLogsBtn.dataset.level ?? 'all') as 'all' | SystemLogLevel;
            systemLogFilterButtons.forEach(systemLogsOther => systemLogsOther.classList.toggle('is-active', systemLogsOther === systemLogsBtn));
            systemLogsRedraw();
        });
    });

    systemLogsRedraw();
    cleanupActiveGroup = subscribeSystemLogs(systemLogsRedraw);
}

// Keep the chunk size choices in the order the view will use them.
const chunkSizeChoices = [
    { value: 1024, label: '1 KiB' },
    { value: 4096, label: '4 KiB (Default)' },
    { value: 16384, label: '16 KiB' },
    { value: 65536, label: '64 KiB' },
    { value: 262144, label: '256 KiB' },
];

function formatFolderBytes(workspaceFolderByteCount: number): string {
    const bytesPerKilobyte = 1024;
    const bytesPerMegabyte = bytesPerKilobyte * 1024;
    const bytesPerGigabyte = bytesPerMegabyte * 1024;
    if (workspaceFolderByteCount < bytesPerKilobyte) return `${workspaceFolderByteCount} B`;
    if (workspaceFolderByteCount < bytesPerMegabyte) return `${(workspaceFolderByteCount / bytesPerKilobyte).toFixed(workspaceFolderByteCount < 10 * bytesPerKilobyte ? 1 : 0)} KB`;
    if (workspaceFolderByteCount < bytesPerGigabyte) return `${(workspaceFolderByteCount / bytesPerMegabyte).toFixed(1)} MB`;
    return `${(workspaceFolderByteCount / bytesPerGigabyte).toFixed(2)} GB`;
}

// Show the saved chunk size and automatic sync preferences.
async function renderSyncPage(displayContentContainer: HTMLElement) {
    // Create the row that holds the chunk size selector.
    const settingsChunkRow = document.createElement('div');
    settingsChunkRow.className = 'settings-row';
    settingsChunkRow.innerHTML = `
        <span class="settings-icon" data-slot="chunk"></span>
        <div class="settings-row-text">
            <label for="settings-chunk-size">Default fixed chunk size</label>
            <p>Block size used when splitting files for incremental sync</p>
        </div>
        <span id="settings-sync-saved" class="settings-saved" role="status"></span>
        <select id="settings-chunk-size">
            ${chunkSizeChoices.map(syncPageChoice => `<option value="${syncPageChoice.value}">${syncPageChoice.label}</option>`).join('')}
        </select>`;
    settingsChunkRow.querySelector('[data-slot="chunk"]')?.appendChild(createLucideIcon(SlidersHorizontal, { size: 16 }));

    // Create the row that holds the auto-sync switch.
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

    displayContentContainer.append(settingsChunkRow, autoSyncRow);
    // Find the chunk size control created in the settings row.
    const settingsChunkSelect = settingsChunkRow.querySelector<HTMLSelectElement>('#settings-chunk-size');
    // Find the switch that enables automatic sync.
    const autoSyncCheckbox = autoSyncRow.querySelector<HTMLInputElement>('#settings-auto-sync');
    // Find the note that displays the result of saving a change.
    const querySelectorNote = settingsChunkRow.querySelector<HTMLElement>('#settings-sync-saved');

    // Show whether the sync preference was saved.
    const notifySyncSaved = (currentStatusMessage: string, settingsIsError: boolean) => {
        if (!querySelectorNote) return;
        querySelectorNote.textContent = currentStatusMessage;
        // Reflect the settings saved error state in the control’s styling.
        querySelectorNote.classList.toggle('settings-saved-error', settingsIsError);
        window.clearTimeout(settingsSavedTimer);
        // Clear successful save feedback after two seconds.
        if (!settingsIsError) settingsSavedTimer = window.setTimeout(() => { querySelectorNote.textContent = ''; }, 2000);
    };

    if (!hasGoBindings()) {
        if (settingsChunkSelect) settingsChunkSelect.value = '4096';
        return;
    }

    try {
        // Load both sync preferences together before updating the controls.
        const [configuredChunkSize, settingsAutoSync] = await Promise.all([GetChunkSize(), GetAutoSync()]);
        // Populate the controls with the settings reported by Go.
        if (settingsChunkSelect) settingsChunkSelect.value = String(configuredChunkSize);
        if (autoSyncCheckbox) autoSyncCheckbox.checked = settingsAutoSync;
    } catch (settingsLoadError) {
        notifySyncSaved(`Cannot load: ${settingsLoadError}`, true);
    }

    settingsChunkSelect?.addEventListener('change', async () => {
        try {
            await SetChunkSize(Number(settingsChunkSelect.value));
            window.dispatchEvent(new CustomEvent('filesync:settings-updated'));
            notifySyncSaved('Saved', false);
        } catch (settingsSaveError) {
            notifySyncSaved(`Error: ${settingsSaveError}`, true);
        }
    });

    autoSyncCheckbox?.addEventListener('change', async () => {
        try {
            await SetAutoSync(autoSyncCheckbox.checked, 'all');
            window.dispatchEvent(new CustomEvent('filesync:settings-updated'));
            notifySyncSaved('Saved', false);
        } catch (preferenceSaveError) {
            notifySyncSaved(`Error: ${preferenceSaveError}`, true);
        }
    });
}

// Show the active device and its coordinator status.
async function renderDevicePage(displayContentContainer: HTMLElement) {
    if (!hasGoBindings()) {
        const peerUpdateNotice = document.createElement('div');
        peerUpdateNotice.className = 'settings-row settings-row-info';
        // Display the new peer update notice text without interpreting it as markup.
        peerUpdateNotice.textContent = 'Device details are available when running the desktop app.';
        displayContentContainer.appendChild(peerUpdateNotice);
        return;
    }

    // Report failure through this view’s status text.
    try {
        const devicePageReg = await GetRegistrationStatus();
        const devicePageFields: { label: string; value: string; copyable?: boolean }[] = [
            { label: 'Device Name', value: devicePageReg.deviceName || 'Not set', copyable: true },
            { label: 'Device ID', value: devicePageReg.deviceId || 'Not registered', copyable: Boolean(devicePageReg.deviceId) },
            { label: 'Role', value: devicePageReg.coordinator ? 'Coordinator' : 'Client' },
            { label: 'Local Address', value: devicePageReg.localAddress || 'Unavailable', copyable: Boolean(devicePageReg.localAddress) },
            { label: 'Coordinator Address', value: devicePageReg.coordinatorAddress || 'None', copyable: Boolean(devicePageReg.coordinatorAddress) },
            { label: 'Registration State', value: devicePageReg.registered ? `Connected (${devicePageReg.state || 'registered'})` : (devicePageReg.state || 'Not connected') },
        ];

        for (const devicePageField of devicePageFields) {
            const currentDataRow = document.createElement('div');
            currentDataRow.className = 'settings-row';

            // Build the settings text col before inserting it into the page.
            const settingsTextCol = document.createElement('div');
            settingsTextCol.className = 'settings-row-text';

            const settingsLabelEl = document.createElement('p');
            settingsLabelEl.className = 'settings-row-title';
            // Display the new settings label text without interpreting it as markup.
            settingsLabelEl.textContent = devicePageField.label;

            const settingsValEl = document.createElement('p');
            settingsValEl.className = 'settings-folder-path';
            // Display the new settings val text without interpreting it as markup.
            settingsValEl.textContent = devicePageField.value;
            settingsTextCol.append(settingsLabelEl, settingsValEl);
            currentDataRow.appendChild(settingsTextCol);

            if (devicePageField.copyable) {
                // Build the settings copy button before inserting it into the page.
                const settingsCopyBtn = document.createElement('button');
                settingsCopyBtn.type = 'button';
                settingsCopyBtn.className = 'settings-open-button settings-copy-button';
                settingsCopyBtn.append(createLucideIcon(Copy, { size: 13 }), document.createTextNode('Copy'));
                // Handle click events from the settings copy button.
                settingsCopyBtn.addEventListener('click', async () => {
                    try {
                        await navigator.clipboard.writeText(devicePageField.value);
                        const lastChildTxt = settingsCopyBtn.lastChild;
                        if (lastChildTxt) lastChildTxt.textContent = 'Copied';
                        // Schedule the view update using the configured delay.
                        window.setTimeout(() => {
                            if (lastChildTxt) lastChildTxt.textContent = 'Copy';
                        }, 1500);
                    } catch {
                        // Clipboard blocked in restricted context.
                    }
                });
                currentDataRow.appendChild(settingsCopyBtn);
            }
            displayContentContainer.appendChild(currentDataRow);
        }
    } catch (currentOperationError) {
        // Build the settings err row before inserting it into the page.
        const settingsErrRow = document.createElement('div');
        settingsErrRow.className = 'settings-row settings-row-info';
        settingsErrRow.textContent = `Cannot load device details: ${currentOperationError}`;
        displayContentContainer.appendChild(settingsErrRow);
    }
}

// Show the folders this installation uses.
async function renderFoldersPage(displayContentContainer: HTMLElement) {
    if (!hasGoBindings()) {
        // Explain why folder information is unavailable in a browser preview.
        const settingsEmptyRow = document.createElement('div');
        settingsEmptyRow.className = 'settings-row settings-row-info';
        settingsEmptyRow.textContent = 'Folder paths are available when running the desktop app.';
        // Place the settings empty row inside the display content.
        displayContentContainer.appendChild(settingsEmptyRow);
        return;
    }

    // Reserve a place for folder loading and action feedback.
    const settingsStatusBanner = document.createElement('p');
    settingsStatusBanner.className = 'settings-folder-status';
    settingsStatusBanner.hidden = true;
    // Place the settings status banner inside the display content.
    displayContentContainer.appendChild(settingsStatusBanner);

    try {
        // Read the local paths and sizes from Go.
        const foldersPageFolders = await GetWorkspaceFolders();
        // Show each app folder with its path and size.
        for (const foldersPageFolder of foldersPageFolders) {
            // Create one settings row for each folder.
            const currentDataRow = document.createElement('div');
            currentDataRow.className = 'settings-row';

            // Create the slot for the folder icon.
            const settingsCategoryIconSlot = document.createElement('span');
            settingsCategoryIconSlot.className = 'settings-icon';
            settingsCategoryIconSlot.appendChild(createLucideIcon(Folder, { size: 16 }));

            // Group the human-readable folder name and path.
            const settingsTextWrap = document.createElement('div');
            settingsTextWrap.className = 'settings-row-text';
            // Show what the folder is used for.
            const createElementTitle = document.createElement('p');
            createElementTitle.className = 'settings-row-title';
            createElementTitle.textContent = foldersPageFolder.label;
            // Show the exact path on this device.
            const settingsPathText = document.createElement('p');
            settingsPathText.className = 'settings-folder-path';
            settingsPathText.textContent = foldersPageFolder.path;
            settingsPathText.title = foldersPageFolder.path;
            // Place the title inside the settings text wrap.
            settingsTextWrap.append(createElementTitle, settingsPathText);

            // Add the formatted folder size to the row.
            const settingsSizeBadge = document.createElement('span');
            settingsSizeBadge.className = 'settings-folder-size';
            settingsSizeBadge.textContent = formatFolderBytes(foldersPageFolder.sizeBytes ?? 0);

            // Let the user open this folder in the operating system.
            const settingsOpenButton = document.createElement('button');
            settingsOpenButton.type = 'button';
            settingsOpenButton.className = 'settings-open-button';
            // Display the new settings open button text without interpreting it as markup.
            settingsOpenButton.textContent = 'Open Folder';
            settingsOpenButton.addEventListener('click', async () => {
                settingsStatusBanner.hidden = true;
                // Update whether the settings open button can accept input.
                settingsOpenButton.disabled = true;
                try {
                    await OpenWorkspaceFolder(foldersPageFolder.key);
                } catch (settingsOpenError) {
                    settingsStatusBanner.textContent = `Could not open ${foldersPageFolder.label}: ${settingsOpenError}`;
                    settingsStatusBanner.hidden = false;
                } finally {
                    settingsOpenButton.disabled = false;
                }
            });

            // Place the settings category icon slot inside the data row.
            currentDataRow.append(settingsCategoryIconSlot, settingsTextWrap, settingsSizeBadge, settingsOpenButton);
            displayContentContainer.appendChild(currentDataRow);
        }
    } catch (settingsLoadError) {
        settingsStatusBanner.textContent = `Cannot load folder paths: ${settingsLoadError}`;
        settingsStatusBanner.hidden = false;
    }
}

// Archive page: one setting row, saved as soon as it changes
async function renderArchivePage(displayContentContainer: HTMLElement) {
    // Create the row that controls automatic archive deletion.
    const autoDeleteRow = document.createElement('div');
    autoDeleteRow.className = 'settings-row';
    autoDeleteRow.innerHTML = `
        <span class="settings-icon" data-slot="clock"></span>
        <div class="settings-row-text">
            <label for="archive-auto-delete">Delete archived files automatically</label>
            <p>Removes files from the archive after the chosen time</p>
        </div>
        <span id="archive-saved" class="settings-saved" role="status"></span>
        <select id="archive-auto-delete">
            ${autoDeleteChoices.map(archivePageChoice => `<option value="${archivePageChoice.value}">${archivePageChoice.label}</option>`).join('')}
        </select>`;
    autoDeleteRow.querySelector('[data-slot="clock"]')?.appendChild(createLucideIcon(Clock, { size: 16 }));

    // Show the retention lock as a separate setting.
    const settingsLockRow = document.createElement('div');
    settingsLockRow.className = 'settings-row settings-row-info';
    settingsLockRow.innerHTML = `
        <span class="settings-icon" data-slot="lock"></span>
        <div class="settings-row-text">
            <p class="settings-row-title">Archived files stay locked for at least 15 days</p>
            <p>A shorter period only applies to newly archived files</p>
        </div>`;
    settingsLockRow.querySelector('[data-slot="lock"]')?.appendChild(createLucideIcon(Lock, { size: 16 }));

    displayContentContainer.append(autoDeleteRow, settingsLockRow);

    // Find the archive retention selector after creating the row.
    const querySelectorDropdown = autoDeleteRow.querySelector<HTMLSelectElement>('#archive-auto-delete');
    if (!hasGoBindings()) {
        if (querySelectorDropdown) querySelectorDropdown.value = 'off';
        return;
    }

    try {
        // Read the saved retention preference and lock length.
        const currentDeviceSettings = await GetArchiveSettings();
        if (querySelectorDropdown) querySelectorDropdown.value = currentDeviceSettings.autoDeleteDays;
    } catch (settingsLoadError) {
        showSaveStatus(`Cannot load: ${settingsLoadError}`, true);
    }
    querySelectorDropdown?.addEventListener('change', () => { void saveAutoDelete(querySelectorDropdown.value); });
}

// Persist the archive retention choice.
async function saveAutoDelete(autoDeleteDays: string) {
    // Skip saving when the archive settings binding is unavailable.
    if (!hasGoBindings()) return;
    try {
        await SaveArchiveSettings(autoDeleteDays);
        showSaveStatus('Saved', false);
    } catch (settingsSaveError) {
        showSaveStatus(`Couldn't save: ${settingsSaveError}`, true);
    }
}

// Small "Saved" note next to the dropdown that disappears after 2 seconds
function showSaveStatus(currentStatusMessage: string, settingsIsError: boolean) {
    // Find the archive note used for save feedback.
    const saveStatusNote = document.getElementById('archive-saved');
    if (!saveStatusNote) return;
    saveStatusNote.textContent = currentStatusMessage;
    // Reflect the settings saved error state in the control’s styling.
    saveStatusNote.classList.toggle('settings-saved-error', settingsIsError);
    window.clearTimeout(settingsSavedTimer);
    if (!settingsIsError) settingsSavedTimer = window.setTimeout(() => { saveStatusNote.textContent = ''; }, 2000);
}
