import { useState, type FormEvent } from 'react';
import api, { errorMessage } from '../api';
import { useToast } from '../ToastContext';
import { BUTTON_SECONDARY, CARD, FIELD } from '../ui';

interface Props {
    applicationId: number;
    until: string | null; // YYYY-MM-DD
    onSaved: () => void;
}

// The company asked to wait: until this day the application is not due and no reminder names it
export default function SnoozeForm({ applicationId, until, onSaved }: Props) {
    const toast = useToast();
    const [day, setDay] = useState(until ?? '');
    const [saving, setSaving] = useState(false);

    const save = async (value: string | null) => {
        setSaving(true);
        try {
            await api.patch(`/api/applications/${applicationId}`, { snoozed_until: value });
            setDay(value ?? '');
            onSaved();
        } catch (e) {
            toast(errorMessage(e));
        } finally {
            setSaving(false);
        }
    };

    const submit = (e: FormEvent) => {
        e.preventDefault();
        void save(day);
    };

    return (
        <form onSubmit={submit} className={`${CARD} flex flex-wrap items-center gap-2 text-sm`}>
            <label htmlFor="snooze">Nachfassen erst ab</label>
            <input
                id="snooze"
                type="date"
                required
                value={day}
                onChange={(e) => setDay(e.target.value)}
                aria-describedby="snooze-hint"
                className={FIELD}
            />
            <button type="submit" disabled={saving || !day || day === until} className={BUTTON_SECONDARY}>
                Merken
            </button>
            {until && (
                <button type="button" disabled={saving} onClick={() => void save(null)} className={BUTTON_SECONDARY}>
                    Aufheben
                </button>
            )}
            <p id="snooze-hint" className="w-full text-muted">
                Bis dahin erinnert dich die App nicht an diese Bewerbung.
            </p>
        </form>
    );
}
