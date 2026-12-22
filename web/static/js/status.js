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

export const LINK_STATE = {
    connected: ['Conectado', 'st-available'],
    connecting: ['Conectando', 'st-suspended'],
    disconnected: ['Desconectado', 'st-unavailable'],
};

export const ERROR_CODES = [
    'ConnectorLockFailure', 'EVCommunicationError', 'GroundFailure', 'HighTemperature', 'InternalError',
    'LocalListConflict', 'OtherError', 'OverCurrentFailure', 'OverVoltage', 'PowerMeterFailure',
    'PowerSwitchFailure', 'ReaderFailure', 'ResetFailure', 'UnderVoltage', 'WeakSignal',
];
