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
  const response = await fetch(`${API_URL}/v1/bank/accounts/balance`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ vpa, pin }),
  });
  const body = await response.json();
  if (!response.ok) throw new Error(body?.error?.message ?? 'Could not load balance');
  return body.balance_minor;
}

export function newAttemptId(): string {
  return `app-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}