// Author: Santosh Tripathee
// Settings page
// Laid out like the Windows Settings app: a back arrow and "Settings" at the
// top, a list of setting groups on the left, and the chosen group's options
// on the right. Right now there is one group, Archive. To add a new group,
// add it to settingsGroups with its own icon and page.

import { GetArchiveSettings, SaveArchiveSettings } from '../wailsjs/go/main/App';

import './settings-page.css';

// Small outline icons, drawn inline so they work offline
const icons = {
    back: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M19 12H5M12 19l-7-7 7-7"/></svg>',
    archive: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="3" width="20" height="5" rx="1"/><path d="M4 8v11a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8M10 12h4"/></svg>',
    clock: '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>',
    lock: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="4" y="11" width="16" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/></svg>',
};

// Archive auto-delete choices. The values match archiveAutoDeleteChoices in archive.go.
const autoDeleteChoices = [
    { value: 'off', label: 'Off' },
    { value: '15', label: '15 days' },
    { value: '30', label: '30 days' },
    { value: '45', label: '45 days' },
];

// The groups in the left list, in order. Each one draws its own page.
const settingsGroups = [
    { id: 'archive', title: 'Archive', icon: icons.archive, render: renderArchivePage },
];

let settingsButton: HTMLButtonElement | null = null;
let settingsPage: HTMLDivElement | null = null;
let selectedGroupID = settingsGroups[0].id;
let savedTimer: number | undefined;

// Called once by main-window.ts, after the main window is on the screen
export function setupSettingsPage() {
    settingsButton = document.querySelector<HTMLButtonElement>('#settings-button');
    settingsButton?.addEventListener('click', openSettingsPage);

    settingsPage = document.createElement('div');
    settingsPage.className = 'settings-page';
    settingsPage.hidden = true;
    settingsPage.innerHTML = `
        <header class="settings-top">
            <button id="settings-back" class="settings-back" type="button" aria-label="Back">${icons.back}</button>
            <span>Settings</span>
        </header>
        <div class="settings-body">
            <nav id="settings-nav" class="settings-nav" aria-label="Settings groups"></nav>
            <main id="settings-content" class="settings-content"></main>
        </div>`;
    document.body.appendChild(settingsPage);

    document.getElementById('settings-back')?.addEventListener('click', closeSettingsPage);

    // Esc works like the back arrow
    document.addEventListener('keydown', (keyEvent) => {
        if (keyEvent.key === 'Escape' && settingsPage && !settingsPage.hidden) closeSettingsPage();
    });
}

function openSettingsPage() {
    if (!settingsPage) return;
    settingsPage.hidden = false;
    renderNav();
    void showGroup(selectedGroupID);
    document.getElementById('settings-back')?.focus();
}

function closeSettingsPage() {
    if (settingsPage) settingsPage.hidden = true;
    settingsButton?.focus();
}

// Left list of groups, with the open one highlighted
function renderNav() {
    const nav = document.getElementById('settings-nav');
    if (!nav) return;
    nav.replaceChildren();
    for (const group of settingsGroups) {
        const item = document.createElement('button');
        item.type = 'button';
        item.className = 'settings-nav-item';
        item.classList.toggle('selected', group.id === selectedGroupID);
        item.innerHTML = `<span class="settings-icon">${group.icon}</span>`;
        const label = document.createElement('span');
        label.textContent = group.title;
        item.appendChild(label);
        item.addEventListener('click', () => {
            selectedGroupID = group.id;
            renderNav();
            void showGroup(group.id);
        });
        nav.appendChild(item);
    }
}

async function showGroup(groupID: string) {
    const content = document.getElementById('settings-content');
    const group = settingsGroups.find(settingsGroup => settingsGroup.id === groupID);
    if (!content || !group) return;
    content.replaceChildren();
    const heading = document.createElement('h1');
    heading.textContent = group.title;
    content.appendChild(heading);
    await group.render(content);
}

// Archive page: one setting row, saved as soon as it changes (like Windows)
async function renderArchivePage(content: HTMLElement) {
    const autoDeleteRow = document.createElement('div');
    autoDeleteRow.className = 'settings-row';
    autoDeleteRow.innerHTML = `
        <span class="settings-icon">${icons.clock}</span>
        <div class="settings-row-text">
            <label for="archive-auto-delete">Delete archived files automatically</label>
            <p>Removes files from the archive after the chosen time</p>
        </div>
        <span id="archive-saved" class="settings-saved" role="status"></span>
        <select id="archive-auto-delete">
            ${autoDeleteChoices.map(choice => `<option value="${choice.value}">${choice.label}</option>`).join('')}
        </select>`;

    const lockRow = document.createElement('div');
    lockRow.className = 'settings-row settings-row-info';
    lockRow.innerHTML = `
        <span class="settings-icon">${icons.lock}</span>
        <div class="settings-row-text">
            <p class="settings-row-title">Archived files stay locked for at least 15 days</p>
            <p>A shorter period only applies to newly archived files</p>
        </div>`;

    content.append(autoDeleteRow, lockRow);

    const dropdown = autoDeleteRow.querySelector<HTMLSelectElement>('#archive-auto-delete');
    try {
        const settings = await GetArchiveSettings();
        if (dropdown) dropdown.value = settings.autoDeleteDays;
    } catch (loadError) {
        showSaved(`Can't load: ${loadError}`, true);
    }
    dropdown?.addEventListener('change', () => { void saveAutoDelete(dropdown.value); });
}

async function saveAutoDelete(autoDeleteDays: string) {
    try {
        await SaveArchiveSettings(autoDeleteDays);
        showSaved('Saved', false);
    } catch (saveError) {
        showSaved(`Couldn't save: ${saveError}`, true);
    }
}

// Small "Saved" note next to the dropdown that disappears after 2 seconds
function showSaved(message: string, isError: boolean) {
    const note = document.getElementById('archive-saved');
    if (!note) return;
    note.textContent = message;
    note.classList.toggle('settings-saved-error', isError);
    window.clearTimeout(savedTimer);
    if (!isError) savedTimer = window.setTimeout(() => { note.textContent = ''; }, 2000);
}