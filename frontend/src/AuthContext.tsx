import { applyTheme } from 'family-hub-theme';
import axios from 'axios';
import { createContext, useCallback, useContext, useEffect, useState, type ReactNode } from 'react';
import api, { errorCode, goToHubLogout, renewsAtHub } from './api';
import type { User } from './types';

// in: logged in; no_access: logged in at the family hub, but not given this app; hub_unavailable: the hub (or the NAS)
// doesn't answer; away: on the way to the hub's login (the API's 401 sends the browser there)
export type AuthState = 'loading' | 'in' | 'no_access' | 'hub_unavailable' | 'away';

interface AuthContextType {
    user: User | null;
    state: AuthState;
    isLoading: boolean;
    logout: () => Promise<void>;
    refreshUser: () => Promise<void>;
    retry: () => void;
}

const AuthContext = createContext<AuthContextType | null>(null);

// Who is logged in: the family hub's login (spec 2026-10-30); the backend asks the hub
export const AuthProvider = ({ children }: { children: ReactNode }) => {
    const [user, setUser] = useState<User | null>(null);
    const [state, setState] = useState<AuthState>('loading');
    // Raised by "Nochmals versuchen": asks the backend once more
    const [attempt, setAttempt] = useState(0);

    useEffect(() => {
        const check = async () => {
            try {
                const found = await api.get<User>('/api/me');
                if (renewsAtHub(found.headers)) {
                    setState('away');
                    return;
                }
                applyTheme(found.data.theme);
                setUser(found.data);
                setState('in');
            } catch (error) {
                const code = errorCode(error);
                const away = axios.isAxiosError(error) && error.response?.status === 401;
                setState(code === 'no_access' ? 'no_access' : away ? 'away' : 'hub_unavailable');
                // Nobody logged in here: the default look. A hub (or NAS) that doesn't answer says nothing about who
                // is here: the look shown stays (light themes design 2026-11-29)
                if (code === 'no_access' || away) applyTheme(null);
            }
        };
        void check();
    }, [attempt]);

    // Reload the current user after their settings change on the server
    const refreshUser = useCallback(async () => {
        const found = (await api.get<User>('/api/me')).data;
        applyTheme(found.theme);
        setUser(found);
    }, []);

    const logout = useCallback(async () => {
        // The hub's login page comes next: the default look there, not this person's
        applyTheme(null);
        await goToHubLogout();
    }, []);

    const retry = useCallback(() => {
        setState('loading');
        setAttempt((n) => n + 1);
    }, []);

    return (
        <AuthContext.Provider value={{ user, state, isLoading: state === 'loading', logout, refreshUser, retry }}>
            {children}
        </AuthContext.Provider>
    );
};

// eslint-disable-next-line react-refresh/only-export-components -- the hook belongs with its provider
export const useAuth = () => {
    const context = useContext(AuthContext);
    if (!context) {
        throw new Error('useAuth must be used within an AuthProvider');
    }
    return context;
};
