import { useEffect, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import api, { errorMessage } from '../api';
import ApplicationForm from '../components/ApplicationForm';
import StatusBadge from '../components/StatusBadge';
import { EVENT_LABELS, STATUS_LABELS, formatDate } from '../labels';
import { useToast } from '../ToastContext';
import { usePageTitle } from '../pageTitle';
import type { ApplicationDetail, ApplicationFormValues, ApplicationSummary, Dashboard, Status } from '../types';
import { BUTTON, CARD, EMPTY_APPLICATION, FIELD } from '../ui';

const TILES: { status: Status; label: string }[] = [
    { status: 'open', label: 'Offen' },
    { status: 'in_contact', label: 'In Kontakt' },
    { status: 'closed_offer', label: 'Zusagen' },
    { status: 'closed_rejection', label: 'Absagen' },
];

function ApplicationRow({ item }: { item: ApplicationSummary }) {
    return (
        <Link
            to={`/bewerbungen/${item.id}`}
            className="glass-card flex items-center gap-3 p-3 hover:border-line-strong"
        >
            <div className="min-w-0 flex-1">
                <div className="truncate font-semibold">
                    {item.company}
                    {item.archived && <span className="ml-2 text-xs font-normal text-muted">archiviert</span>}
                </div>
                <div className="truncate text-sm text-muted">
                    {item.position || '–'}
                    {item.location && ` · ${item.location}`}
                </div>
            </div>
            <div className="text-right text-xs text-muted">
                <StatusBadge status={item.status} closedBy={item.closed_by} />
                {item.closed_note && <div className="mt-1 max-w-48 truncate italic">{item.closed_note}</div>}
                <div className="mt-1">
                    {item.last_event_type
                        ? `${EVENT_LABELS[item.last_event_type]}, ${formatDate(item.last_event_at)}`
                        : 'noch nichts erfasst'}
                </div>
            </div>
        </Link>
    );
}

export default function Overview() {
    const navigate = useNavigate();
    const toast = useToast();
    const [dashboard, setDashboard] = useState<Dashboard | null>(null);
    const [items, setItems] = useState<ApplicationSummary[]>([]);
    const [status, setStatus] = useState<Status | ''>('');
    const [query, setQuery] = useState('');
    const [includeArchived, setIncludeArchived] = useState(false);
    const [creating, setCreating] = useState(false);
    usePageTitle(null);

    useEffect(() => {
        api.get<Dashboard>('/api/dashboard')
            .then((response) => setDashboard(response.data))
            .catch((e) => toast(errorMessage(e)));
    }, [toast]);

    useEffect(() => {
        // Wait until typing in the search field pauses
        const timer = setTimeout(() => {
            api.get<ApplicationSummary[]>('/api/applications', {
                params: { status: status || undefined, q: query || undefined, include_archived: includeArchived },
            })
                .then((response) => setItems(response.data))
                .catch((e) => toast(errorMessage(e)));
        }, 250);
        return () => clearTimeout(timer);
    }, [status, query, includeArchived, toast]);

    const create = async (values: ApplicationFormValues) => {
        const response = await api.post<ApplicationDetail>('/api/applications', values);
        navigate(`/bewerbungen/${response.data.id}`);
    };

    return (
        <div className="space-y-6">
            <h1 className="text-2xl font-bold">Übersicht</h1>
            <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
                {TILES.map((tile) => (
                    <button
                        key={tile.status}
                        type="button"
                        onClick={() => setStatus(status === tile.status ? '' : tile.status)}
                        // Filters the list below while pressed: said by the border, and to screen readers by this
                        aria-pressed={status === tile.status}
                        className={`${CARD} text-left ${status === tile.status ? 'border-accent' : ''}`}
                    >
                        <div className="text-3xl font-bold">{dashboard?.counts[tile.status] ?? '–'}</div>
                        <div className="text-sm text-muted">{tile.label}</div>
                    </button>
                ))}
            </div>

            {dashboard && dashboard.suggestion_count > 0 && (
                <div className="grid grid-cols-2 gap-3">
                    <Link to="/vorschlaege" className={`${CARD} hover:border-line-strong`}>
                        <div className="text-3xl font-bold">{dashboard.suggestion_count}</div>{' '}
                        <div className="text-sm text-muted">
                            {dashboard.suggestion_count === 1 ? 'offener Vorschlag' : 'offene Vorschläge'}
                        </div>
                    </Link>
                    {dashboard.deadline_soon_count > 0 && (
                        <Link to="/vorschlaege" className={`${CARD} border-warning/60 hover:border-warning`}>
                            <div className="text-3xl font-bold text-warning">{dashboard.deadline_soon_count}</div>{' '}
                            <div className="text-sm text-muted">
                                {dashboard.deadline_soon_count === 1 ? 'Frist' : 'Fristen'} in den nächsten 7 Tagen
                            </div>
                        </Link>
                    )}
                </div>
            )}

            {dashboard && dashboard.due.length > 0 && (
                <section className={`${CARD} border-warning/60`}>
                    <h2 className="mb-2 font-bold text-warning">Nachfragen fällig</h2>
                    <ul className="space-y-1 text-sm">
                        {dashboard.due.map((d) => (
                            <li key={d.id}>
                                <Link to={`/bewerbungen/${d.id}`} className="hover:underline">
                                    {d.company}
                                    {d.position && ` – ${d.position}`}
                                </Link>
                                <span className="text-muted"> · seit {d.days_since_last} Tagen nichts mehr</span>
                            </li>
                        ))}
                    </ul>
                </section>
            )}

            <section className="space-y-3">
                <div className="flex flex-wrap items-center gap-2">
                    <h2 className="mr-auto text-xl font-bold">Bewerbungen</h2>
                    <button type="button" onClick={() => setCreating(true)} className={BUTTON}>
                        Neue Bewerbung
                    </button>
                </div>
                {creating && (
                    <div className={CARD}>
                        <ApplicationForm
                            initial={EMPTY_APPLICATION}
                            submitLabel="Erstellen"
                            onSubmit={create}
                            onCancel={() => setCreating(false)}
                        />
                    </div>
                )}
                <div className="flex flex-wrap items-center gap-2">
                    <input
                        type="search"
                        placeholder="Suchen…"
                        aria-label="Bewerbungen suchen"
                        value={query}
                        onChange={(e) => setQuery(e.target.value)}
                        className={`${FIELD} min-w-40 flex-1`}
                    />
                    <select
                        value={status}
                        onChange={(e) => setStatus(e.target.value as Status | '')}
                        aria-label="Status"
                        className={FIELD}
                    >
                        <option value="">Alle Status</option>
                        {Object.entries(STATUS_LABELS).map(([value, label]) => (
                            <option key={value} value={value}>
                                {label}
                            </option>
                        ))}
                    </select>
                    <label className="flex items-center gap-2 text-sm text-ink">
                        <input
                            type="checkbox"
                            checked={includeArchived}
                            onChange={(e) => setIncludeArchived(e.target.checked)}
                        />
                        Archivierte zeigen
                    </label>
                </div>
                <div className="space-y-2">
                    {items.map((item) => (
                        <ApplicationRow key={item.id} item={item} />
                    ))}
                    {items.length === 0 && <p className="text-muted">Keine Bewerbungen gefunden.</p>}
                </div>
            </section>
        </div>
    );
}
