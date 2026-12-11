import * as React from 'react';
import { Text as RNText, TextInput, type TextInputProps, type TextProps } from 'react-native';

import { cn } from '@/lib/utils';

export function Input({ className, ...props }: TextInputProps & { className?: string }) {
  return (
    <TextInput
      className={cn('h-11 rounded-md border border-zinc-200 bg-white px-3 text-sm text-zinc-950 dark:border-zinc-700 dark:bg-zinc-950 dark:text-zinc-50', className)}
      placeholderTextColor="#a1a1aa"
      {...props}
    />
  );
}

export function Label({ className, ...props }: TextProps & { className?: string }) {
  return <RNText className={cn('text-sm font-medium text-zinc-950 dark:text-zinc-50', className)} {...props} />;
}

export function Badge({ className, children }: { className?: string; children: React.ReactNode }) {
  return (
    <RNText className={cn('self-start rounded-full bg-zinc-100 px-2.5 py-1 text-xs font-medium text-zinc-700 dark:bg-zinc-800 dark:text-zinc-200', className)}>
      {children}
    </RNText>
  );
}