import { Platform } from 'react-native';

const fallback =
  Platform.select({ android: 'http://10.0.2.2:8080', default: 'http://127.0.0.1:8080' }) ??
  'http://127.0.0.1:8080';

export const API_URL = process.env.EXPO_PUBLIC_SANDYPAY_API_URL ?? fallback;

export type CheckoutSession = {
  id: string;
  order_id: string;
  amount_minor: number;
  currency: string;
  receipt: string;
  status: 'open' | 'completed' | 'expired';
  payment_id?: string;
  payment_status?: string;
  failure_reason?: string;
  expires_at: string;
};

export type Payment = {
  id: string;
  order_id: string;
  amount_minor: number;
  currency: string;
  status: 'processing' | 'succeeded' | 'failed' | 'pending';
  failure_reason?: string;
};

export async function getCheckout(sessionId: string): Promise<CheckoutSession> {
  const response = await fetch(`${API_URL}/v1/checkout/${sessionId}`);
  if (!response.ok) throw new Error('Checkout not found');
  return response.json();
}

export async function payCheckout(
  sessionId: string,
  input: { attemptId: string; vpa: string; pin: string },
): Promise<Payment> {
  const response = await fetch(`${API_URL}/v1/checkout/${sessionId}/pay`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      attempt_id: input.attemptId,
      method: 'upi',
      vpa: input.vpa,
      pin: input.pin,
    }),
  });
  const body = await response.json();
  if (!response.ok) throw new Error(body?.error?.message ?? 'Payment could not be started');
  return body;
}

export { formatAmount, parseSessionId } from './session';

export async function getBalance(vpa: string, pin: string): Promise<number> {
  return (await getAccount(vpa, pin)).balance_minor;
}

export type BankTransaction = { reference: string; kind: 'debit' | 'credit'; amount_minor: number; created_at: string };
export type Account = { vpa: string; holder_name: string; balance_minor: number; transactions?: BankTransaction[] };
export type CollectRequest = {
  payment_id: string;
  merchant: string;
  amount_minor: number;
  receipt: string;
  created_at: string;
  expires_at: string;
};

async function bankPost<T>(path: string, body: object): Promise<T> {
  const response = await fetch(`${API_URL}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  const data = await response.json();
  if (!response.ok) throw new Error(data?.error?.message ?? 'Request failed');
  return data;
}

export function getAccount(vpa: string, pin: string): Promise<Account> {
  return bankPost('/v1/bank/accounts/balance', { vpa, pin });
}

export async function getCollectRequests(vpa: string, pin: string): Promise<CollectRequest[]> {
  return (await bankPost<{ requests: CollectRequest[] }>('/v1/bank/collect_requests', { vpa, pin })).requests;
}

export function respondCollect(paymentId: string, vpa: string, pin: string, approve: boolean): Promise<Payment> {
  return bankPost(`/v1/bank/collect_requests/${paymentId}/respond`, { vpa, pin, approve });
}

export function newAttemptId(): string {
  return `app-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}