// Vocabulary of the connector and link states. The class drives the colour.

export const CONNECTOR_STATUS = {
    Available: ['Disponível', 'available'],
    Preparing: ['Preparando', 'preparing'],
    Charging: ['Carregando', 'charging'],
    SuspendedEV: ['Pausado pelo veículo', 'suspended'],
    SuspendedEVSE: ['Pausado pelo carregador', 'suspended'],
    Finishing: ['Finalizando', 'finishing'],
    Reserved: ['Reservado', 'reserved'],
    Unavailable: ['Indisponível', 'unavailable'],
    Faulted: ['Com falha', 'faulted'],
};

export const statusLabel = (status) => CONNECTOR_STATUS[status]?.[0] || status || '—';
export const statusClass = (status) => `st-${CONNECTOR_STATUS[status]?.[1] || 'unavailable'}`;

/**
 * linkState names the OCPP link. Between two attempts the backend says
 * "disconnected" but keeps retrying; only the attempt count or the last error
 * tell that apart from a deliberate disconnect.
 */
export function linkState({ state, reconnectAttempts, lastError }) {
    if (state === 'connected') return { label: 'Conectado', tone: 'st-available', active: true };
    if (state === 'connecting') return { label: 'Conectando', tone: 'st-suspended', active: true };
    if (reconnectAttempts > 0 || lastError) return { label: 'Aguardando nova tentativa', tone: 'st-suspended', active: true, waiting: true };
    return { label: 'Desconectado', tone: 'st-unavailable', active: false };
}

export const ERROR_CODES = [
    'ConnectorLockFailure', 'EVCommunicationError', 'GroundFailure', 'HighTemperature', 'InternalError',
    'LocalListConflict', 'OtherError', 'OverCurrentFailure', 'OverVoltage', 'PowerMeterFailure',
    'PowerSwitchFailure', 'ReaderFailure', 'ResetFailure', 'UnderVoltage', 'WeakSignal',
];
