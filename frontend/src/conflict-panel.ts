/*
 * This conflict-resolution interface was written by Santosh Tripathee.
 * It controls FileSync's conflict alert banner, conflict comparison dialog,
 * resolution choices, navigation badge, and post-resolution confirmation.
 */

import { GetConflictDetails, GetOpenFileConflicts, GetRegisteredDevices, GetRegistrationStatus, ResolveFileVersionConflict } from '../wailsjs/go/main/App';
import { main } from '../wailsjs/go/models';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { AlertTriangle, ArrowLeftRight, Check, Copy, Download, Laptop, ShieldCheck, X, createLucideIcon } from './icons';

import './conflict-panel.css';


/*
 * Check whether Wails has mounted the generated Go backend bindings.
 */
const bindingsReady = () => Boolean((window as { go?: unknown }).go);


/*
 * Check whether the Wails runtime is available before registering events.
 */
const runtimeReady = () => Boolean((window as { runtime?: unknown }).runtime);


/*
 * Define the three conflict-resolution choices displayed to the user.
 * Each choice contains its label, icon, visual tone, and explanation.
 */
const RESOLUTION_OPTIONS = [
    {
        choice: 'keep-both', title: 'Keep both', icon: Copy, tone: 'green', recommended: true,
        describe: (fileName: string, peerLabel: string) => `This device's version stays. ${peerLabel}'s is saved as ${conflictCopyFilename(fileName)}`,
    },
    {
        choice: 'keep-mine', title: 'Keep mine', icon: Laptop, tone: 'blue', recommended: false,
        describe: (_fileName: string, peerLabel: string) => `This device's version stays. ${peerLabel}'s stays archived`,
    },
    {
        choice: 'use-incoming', title: 'Use incoming', icon: Download, tone: 'amber', recommended: false,
        describe: (_fileName: string, peerLabel: string) => `${peerLabel}'s version replaces this one. This one is backed up first`,
    },
] as const;


/*
 * Headings used by the confirmation notice after a conflict is resolved.
 */
const OUTCOME_HEADINGS: Record<string, string> = {
    'keep-both': 'Kept both versions',
    'keep-mine': 'Kept my version',
    'use-incoming': 'Using the other version',
};


/* References to the conflict UI elements created during setup. */
let navBtn: HTMLButtonElement | null = null;
let alertBackdrop: HTMLDivElement | null = null;
let modalDialog: HTMLDialogElement | null = null;
let toastEl: HTMLDivElement | null = null;
let toastTimer: number | undefined;


/*
 * Create the conflict alert banner, native resolution dialog, confirmation
 * notice, and backend event listeners used by the Conflicts interface.
 */
export function setupConflictPanel() {
    navBtn = document.querySelector<HTMLButtonElement>('#conflicts-button');
    navBtn?.addEventListener('click', () => { void openConflictModal(); });


    /*
     * Create the immediate conflict notification that blocks the workspace
     * until the user chooses Take action or Review later.
     */
    alertBackdrop = document.createElement('div');
    alertBackdrop.className = 'conflict-backdrop';
    alertBackdrop.hidden = true;

    alertBackdrop.innerHTML = [
        '<div class="conflict-banner" role="alertdialog" aria-modal="true" aria-labelledby="conflict-banner-title">',
        '<div id="conflict-banner-icon" class="conflict-banner-icon"></div>',
        '<p class="conflict-banner-title" id="conflict-banner-title">CONFLICT DETECTED</p>',
        '<div class="conflict-banner-actions">',
        '<button id="conflict-take-action" class="conflict-button-danger" type="button">Take action</button>',
        '<button id="conflict-review-later" class="conflict-button-plain" type="button">Review later</button>',
        '</div>',
        '</div>',
    ].join('');

    alertBackdrop.querySelector('#conflict-banner-icon')?.appendChild(createLucideIcon(ArrowLeftRight, { size: 22 }));
    document.body.appendChild(alertBackdrop);


    /*
     * Build the main native dialog where local and incoming versions are
     * compared and the user selects how the conflict should be resolved.
     */
    modalDialog = document.createElement('dialog');
    modalDialog.id = 'conflict-dialog';
    modalDialog.className = 'conflict-dialog';
    modalDialog.setAttribute('aria-labelledby', 'conflict-panel-heading');

    modalDialog.innerHTML = [
        '<div class="conflict-panel-shell">',
        '<div class="conflict-panel-topbar">',
        '<div class="conflict-panel-heading-group">',
        '<span id="conflict-dialog-icon" class="icon-slot-16"></span>',
        '<span id="conflict-panel-topbar-label">Synchronization Conflicts</span>',
        '</div>',
        '<button id="conflict-panel-close" class="conflict-close-button" type="button" aria-label="Close conflicts dialog"></button>',
        '</div>',
        '<div id="conflict-panel-body" class="conflict-panel-body"></div>',
        '</div>',
    ].join('');

    modalDialog.querySelector('#conflict-dialog-icon')?.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));
    modalDialog.querySelector('#conflict-panel-close')?.appendChild(createLucideIcon(X, { size: 16 }));
    document.body.appendChild(modalDialog);


    /*
     * Create the small confirmation notice displayed after a conflict choice
     * has been successfully saved.
     */
    toastEl = document.createElement('div');
    toastEl.className = 'conflict-done';
    toastEl.setAttribute('role', 'status');
    toastEl.hidden = true;
    document.body.appendChild(toastEl);


    // Connect the banner and dialog controls.
    document.getElementById('conflict-panel-close')?.addEventListener('click', closeConflictModal);

    document.getElementById('conflict-take-action')?.addEventListener('click', () => {
        dismissAlertBanner();
        void openConflictModal();
    });

    document.getElementById('conflict-review-later')?.addEventListener('click', dismissAlertBanner);


    // Clicking directly on the dialog backdrop closes the conflict window.
    modalDialog.addEventListener('click', (ev) => {
        if (ev.target === modalDialog) closeConflictModal();
    });


    // Return keyboard focus to the Conflicts navigation button after closing.
    modalDialog.addEventListener('close', () => {
        navBtn?.focus();
    });


    /*
     * React immediately when the Go backend detects a new synchronization
     * conflict. Open dialogs refresh directly; otherwise the alert is shown.
     */
    if (runtimeReady()) {
        EventsOn('conflict-detected', () => {
            void syncConflictBadge();

            if (modalDialog?.open) {
                void renderActiveConflict();
            } else {
                revealAlertBanner();
            }
        });
    }


    // Load the initial number of unresolved conflicts when Wails is ready.
    if (bindingsReady()) {
        void syncConflictBadge();
    }
}


/*
 * Show the blocking conflict notification and move keyboard focus to its
 * primary Take action button.
 */
function revealAlertBanner() {
    if (alertBackdrop) alertBackdrop.hidden = false;
    document.getElementById('conflict-take-action')?.focus();
}


/*
 * Hide the conflict notification while leaving the unresolved conflict stored
 * for later review.
 */
function dismissAlertBanner() {
    if (alertBackdrop) alertBackdrop.hidden = true;
}


/*
 * Open the conflict-resolution dialog and display the oldest unresolved
 * conflict currently waiting for a decision.
 */
async function openConflictModal() {
    if (!modalDialog) return;

    dismissAlertBanner();

    if (!modalDialog.open) {
        modalDialog.showModal();
    }

    await renderActiveConflict();
}


/*
 * Close the native conflict dialog when it is currently open.
 */
function closeConflictModal() {
    if (modalDialog?.open) modalDialog.close();
}


/*
 * Rebuild the Conflicts sidebar button and display the number of unresolved
 * conflicts when one or more are pending.
 */
function setNavBadgeCount(pending: number) {
    if (!navBtn) return;

    const iconWrap = document.createElement('span');
    iconWrap.className = 'nav-icon-slot';
    iconWrap.appendChild(createLucideIcon(AlertTriangle, { size: 16 }));

    const labelWrap = document.createElement('span');
    labelWrap.textContent = 'Conflicts';

    // Remove the previous badge before rebuilding the button.
    navBtn.replaceChildren(iconWrap, labelWrap);

    if (pending > 0) {
        navBtn.appendChild(buildTextEl('span', 'conflict-count-badge', String(pending)));
    }

    // The CSS warning appearance is only active while conflicts exist.
    navBtn.classList.toggle('has-conflicts', pending > 0);
}


/*
 * Request the current conflict list from the backend and synchronize the
 * sidebar badge with the number of unresolved records.
 */
async function syncConflictBadge() {
    try {
        const list = await GetOpenFileConflicts();
        setNavBadgeCount(list.length);

    } catch (err) {
        if (navBtn) navBtn.title = `Cannot load conflicts: ${err}`;
    }
}


/*
 * Load the next unresolved conflict and render its local/incoming comparison,
 * metadata, and available resolution choices inside the dialog.
 */
async function renderActiveConflict() {
    const bodyEl = document.getElementById('conflict-panel-body');
    if (!bodyEl) return;


    // Fall back to the empty state when the Wails backend is unavailable.
    if (!bindingsReady()) {
        setNavBadgeCount(0);
        bodyEl.replaceChildren(buildEmptyConflictState());
        return;
    }


    /*
     * Fetch all unresolved conflict records so the interface knows both which
     * conflict should be shown first and how many remain in the queue.
     */
    let pending: main.ConflictRecord[];

    try {
        pending = await GetOpenFileConflicts();

    } catch (err) {
        bodyEl.textContent = `Cannot load conflicts: ${err}`;
        return;
    }

    setNavBadgeCount(pending.length);


    // Show a simple completion state when no unresolved conflicts remain.
    if (pending.length === 0) {
        bodyEl.replaceChildren(buildEmptyConflictState());
        return;
    }


    /*
     * Resolve readable local/peer names and optional file-version details.
     * The first pending conflict becomes the active conflict shown to the user.
     */
    const head = pending[0];

    const [peerNames, localName] = await Promise.all([
        fetchPeerNameMap(),
        fetchLocalDeviceName(),
    ]);

    let details: main.ConflictDetails | null = null;

    try {
        details = await GetConflictDetails(head.id);

    } catch {
        // Metadata preview is optional; conflict resolution still works without it.
    }


    bodyEl.replaceChildren(
        buildConflictComparisonView(
            head,
            pending.length,
            details,
            peerNames,
            localName,
        ),
    );


    // Default keyboard focus to Keep both, which is the recommended safe choice.
    bodyEl.querySelector<HTMLButtonElement>('.conflict-button-primary')?.focus();
}


/*
 * Build the message displayed when there are currently no unresolved
 * synchronization conflicts.
 */
function buildEmptyConflictState(): HTMLElement {
    const box = document.createElement('div');
    box.className = 'conflict-empty';

    box.append(
        buildTextEl('p', 'conflict-empty-title', 'No conflicts are waiting for a decision.'),
        buildTextEl('p', '', 'Files modified independently on two devices appear here.'),
        buildButtonEl('Close', 'conflict-button-plain', closeConflictModal),
    );

    return box;
}


/*
 * Build the complete comparison interface for one conflict, including local
 * and incoming file information, resolution choices, and conflict metadata.
 */
function buildConflictComparisonView(
    record: main.ConflictRecord,
    totalPending: number,
    details: main.ConflictDetails | null,
    peerNames: Map<string, string>,
    localName: string,
): HTMLElement {

    // Convert the sender's device ID into a readable device name when possible.
    const senderLabel = formatPeerLabel(record.senderDeviceId, peerNames);
    const root = document.createElement('div');


    /*
     * Build the heading that identifies the conflict, affected filename, and
     * current position in the unresolved-conflict queue.
     */
    const header = document.createElement('div');
    header.className = 'conflict-header';

    const iconWrap = document.createElement('div');
    iconWrap.className = 'conflict-header-icon';
    iconWrap.appendChild(createLucideIcon(ArrowLeftRight, { size: 18 }));

    const titleBlock = document.createElement('div');
    titleBlock.className = 'conflict-header-text';

    const heading = buildTextEl('h2', '', 'A file was changed on 2 devices');
    heading.id = 'conflict-panel-heading';

    const fileRow = document.createElement('p');
    fileRow.className = 'conflict-file-line';

    fileRow.append(
        buildTextEl('span', 'conflict-muted', 'File name: '),
        buildTextEl('span', 'conflict-file-name', record.fileId),
    );

    titleBlock.append(
        heading,
        fileRow,
        buildTextEl(
            'p',
            'conflict-muted conflict-small',
            'Both versions are safe. Pick which one to keep.',
        ),
    );

    header.append(
        iconWrap,
        titleBlock,
        buildTextEl('span', 'conflict-counter', `1 of ${totalPending}`),
    );


    /*
     * Display the version stored on this device beside the version received
     * from the other device so the user can compare them before deciding.
     */
    const comparisonGrid = document.createElement('div');
    comparisonGrid.className = 'conflict-versions';

    comparisonGrid.append(
        buildSideCard(
            'mine',
            localName ? `This device · ${localName}` : 'This device',
            details?.mine,
        ),
        buildSideCard(
            'other',
            `From ${senderLabel}`,
            details?.other,
        ),
    );


    /*
     * Generate the resolution rows from RESOLUTION_OPTIONS so all choices use
     * the same structure while retaining their different icons and descriptions.
     */
    const actionsList = document.createElement('div');
    actionsList.className = 'conflict-choices';

    for (const opt of RESOLUTION_OPTIONS) {
        const row = document.createElement('div');
        row.className = 'conflict-choice';

        const badge = document.createElement('div');
        badge.className = `conflict-choice-icon tone-${opt.tone}`;
        badge.appendChild(createLucideIcon(opt.icon, { size: 16 }));

        const copy = document.createElement('div');
        copy.className = 'conflict-choice-text';

        const titleEl = buildTextEl('p', 'conflict-choice-title', opt.title);

        if (opt.recommended) {
            titleEl.appendChild(
                buildTextEl('span', 'conflict-recommended', 'Recommended'),
            );
        }

        copy.append(
            titleEl,
            buildTextEl(
                'p',
                'conflict-muted conflict-small',
                opt.describe(record.fileId, senderLabel),
            ),
        );

        const actionBtn = buildButtonEl(
            opt.title,
            opt.recommended ? 'conflict-button-primary' : 'conflict-button-plain',
            () => {
                void applyResolutionChoice(record, opt.choice, actionsList);
            },
        );

        row.append(badge, copy, actionBtn);
        actionsList.appendChild(row);
    }


    /*
     * The footer reassures the user that FileSync preserves data and also
     * records when the conflict was originally detected.
     */
    const footer = document.createElement('div');
    footer.className = 'conflict-footer';

    const note = document.createElement('p');
    note.className = 'conflict-muted conflict-small conflict-safe';

    note.append(
        createLucideIcon(ShieldCheck, { size: 14 }),
        document.createTextNode(
            ` Nothing is deleted · Detected ${formatIsoTime(record.detectedAt)}`,
        ),
    );

    footer.append(
        note,
        buildButtonEl(
            'Decide later',
            'conflict-button-plain',
            closeConflictModal,
        ),
    );


    /*
     * Resolution errors are written into this live status line without
     * rebuilding the entire dialog.
     */
    const statusLine = document.createElement('p');
    statusLine.id = 'conflict-panel-status';
    statusLine.setAttribute('role', 'status');


    root.append(
        header,
        comparisonGrid,
        actionsList,
        statusLine,
        footer,
    );

    return root;
}


/*
 * Build one side of the version comparison using its size, modification time,
 * and optional text preview when the backend provides those details.
 */
function buildSideCard(
    side: 'mine' | 'other',
    heading: string,
    info: main.VersionDetails | undefined,
): HTMLElement {

    const card = document.createElement('div');
    card.className = `conflict-version owner-${side}`;

    const inner = document.createElement('div');
    inner.className = 'conflict-version-body';

    inner.appendChild(
        buildTextEl('p', 'conflict-version-label', heading),
    );


    /*
     * Text files may include a short preview. Binary formats still show their
     * size and modification time but use a No preview message instead.
     */
    if (info?.found) {
        inner.appendChild(
            buildTextEl(
                'p',
                'conflict-version-meta',
                `${formatByteSize(info.sizeBytes)} · ${formatIsoTime(info.modifiedAt)}`,
            ),
        );

        inner.appendChild(
            info.preview
                ? buildTextEl('pre', 'conflict-preview', info.preview)
                : buildTextEl(
                    'p',
                    'conflict-preview conflict-preview-none',
                    'No preview for this file type',
                ),
        );

    } else {
        inner.appendChild(
            buildTextEl(
                'p',
                'conflict-version-meta',
                'Details not available',
            ),
        );
    }


    card.appendChild(inner);
    return card;
}


/*
 * Send the selected conflict decision to the Go backend, update the conflict
 * queue, and display which versions were preserved by the resolution.
 */
async function applyResolutionChoice(
    record: main.ConflictRecord,
    choice: string,
    actionsContainer: HTMLElement,
) {

    // Disable every resolution button while the backend applies the decision.
    actionsContainer.querySelectorAll('button').forEach(btn => {
        btn.disabled = true;
    });


    try {
        const outcome = await ResolveFileVersionConflict(record.id, choice);


        /*
         * Notify the rest of the frontend that a conflict was resolved so
         * file lists and other interested components can refresh themselves.
         */
        window.dispatchEvent(
            new CustomEvent(
                'filesync:conflict-resolved',
                {
                    detail: {
                        fileId: record.fileId,
                        choice,
                    },
                },
            ),
        );


        displayToast(
            OUTCOME_HEADINGS[choice] ?? 'Done',
            outcome.saved ?? [],
        );


        /*
         * Reload unresolved conflicts after the backend finishes. Close the
         * dialog when the queue is empty; otherwise advance to the next one.
         */
        const left = await GetOpenFileConflicts();
        setNavBadgeCount(left.length);

        if (left.length === 0) {
            closeConflictModal();
        } else {
            await renderActiveConflict();
        }

    } catch (err) {

        // Keep the current conflict visible if the backend could not save the choice.
        const statusEl = document.getElementById('conflict-panel-status');

        if (statusEl) {
            statusEl.textContent = `Couldn't finish this choice for ${record.fileId}: ${err}`;
        }


        // Re-enable the choices so the user can retry after a failed request.
        actionsContainer.querySelectorAll('button').forEach(btn => {
            btn.disabled = false;
        });
    }
}


/*
 * Display a temporary confirmation notice describing the selected resolution
 * and any local/incoming versions that FileSync preserved.
 */
function displayToast(
    heading: string,
    preserved: main.SavedVersion[],
) {
    if (!toastEl) return;

    toastEl.replaceChildren();


    const iconWrap = document.createElement('div');
    iconWrap.className = 'conflict-done-icon';
    iconWrap.appendChild(createLucideIcon(Check, { size: 15 }));


    const body = document.createElement('div');
    body.className = 'conflict-done-text';

    body.appendChild(
        buildTextEl('p', 'conflict-done-title', heading),
    );


    /*
     * When the backend preserved one or more versions, show their ownership
     * and exact filesystem paths in the confirmation notice.
     */
    if (preserved.length > 0) {
        body.appendChild(
            buildTextEl(
                'p',
                'conflict-muted conflict-small',
                'Saved:',
            ),
        );

        const list = document.createElement('div');
        list.className = 'conflict-saved-list';

        for (const item of preserved) {
            list.append(
                buildTextEl(
                    'span',
                    `conflict-saved-owner owner-${item.owner}`,
                    item.owner === 'mine' ? 'Mine' : 'Other',
                ),
                buildTextEl(
                    'span',
                    'conflict-saved-path',
                    item.path,
                ),
            );
        }

        body.appendChild(list);
    }


    toastEl.append(iconWrap, body);
    toastEl.hidden = false;


    /*
     * Replace any existing timer so repeated resolutions keep the newest
     * confirmation visible for the full six seconds.
     */
    window.clearTimeout(toastTimer);

    toastTimer = window.setTimeout(() => {
        if (toastEl) toastEl.hidden = true;
    }, 6000);
}


/*
 * Build a lookup table from registered device IDs to human-readable names.
 * A short timeout prevents a slow coordinator lookup from blocking the
 * conflict dialog.
 */
async function fetchPeerNameMap(): Promise<Map<string, string>> {
    const map = new Map<string, string>();

    try {
        const deadline = new Promise<never>((_, reject) => {
            window.setTimeout(
                () => reject(new Error('timed out')),
                1500,
            );
        });


        /*
         * Whichever completes first wins: the coordinator response or the
         * timeout. Conflict resolution can still continue if lookup stalls.
         */
        const peers = await Promise.race([
            GetRegisteredDevices(),
            deadline,
        ]);

        for (const peer of peers) {
            map.set(peer.id, peer.name);
        }

    } catch {
        // Fall back to truncated IDs if coordinator lookup stalls.
    }

    return map;
}


/*
 * Request the friendly name assigned to the local FileSync device.
 */
async function fetchLocalDeviceName(): Promise<string> {
    try {
        const st = await GetRegistrationStatus();
        return st.deviceName ?? '';

    } catch {
        return '';
    }
}


/*
 * Convert a peer device ID into a readable label, preferring its registered
 * device name and falling back to a shortened ID.
 */
function formatPeerLabel(
    deviceID: string,
    map: Map<string, string>,
): string {
    if (!deviceID) return 'the other device';

    return map.get(deviceID)
        ?? `Device ${deviceID.slice(0, 8)}`;
}


/*
 * Generate the filename FileSync shows when the incoming version is preserved
 * as a separate conflict copy.
 */
function conflictCopyFilename(fileName: string): string {
    const dotIdx = fileName.lastIndexOf('.');

    return dotIdx > 0
        ? `${fileName.slice(0, dotIdx)} (conflict copy)${fileName.slice(dotIdx)}`
        : `${fileName} (conflict copy)`;
}


/*
 * Convert a raw byte count into a compact size used by the version cards.
 */
function formatByteSize(bytes: number): string {
    if (bytes < 1024) return `${bytes} bytes`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}


/*
 * Convert an ISO timestamp returned by the backend into the local device
 * date/time format while preserving the original text if parsing fails.
 */
function formatIsoTime(iso: string): string {
    const parsed = new Date(iso);

    return Number.isNaN(parsed.getTime())
        ? iso
        : parsed.toLocaleString([], {
            month: 'short',
            day: 'numeric',
            hour: 'numeric',
            minute: '2-digit',
        });
}


/*
 * Create a standard conflict button and attach its click handler.
 */
function buildButtonEl(
    label: string,
    className: string,
    handler: () => void,
): HTMLButtonElement {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = className;
    btn.textContent = label;
    btn.addEventListener('click', handler);

    return btn;
}


/*
 * Create a plain-text DOM element with an optional CSS class.
 */
function buildTextEl(
    tag: string,
    className: string,
    content: string,
): HTMLElement {
    const el = document.createElement(tag);

    if (className) el.className = className;

    el.textContent = content;
    return el;
}