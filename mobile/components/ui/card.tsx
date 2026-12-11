import * as React from 'react';
import { Text as RNText, View, type TextProps, type ViewProps } from 'react-native';

import { cn } from '@/lib/utils';

export function Card({ className, ...props }: ViewProps & { className?: string }) {
  return <View className={cn('rounded-xl border border-zinc-200 bg-white dark:border-zinc-800 dark:bg-zinc-950', className)} {...props} />;
}
export function CardHeader({ className, ...props }: ViewProps & { className?: string }) {
  return <View className={cn('gap-1.5 p-5', className)} {...props} />;
}
export function CardTitle({ className, ...props }: TextProps & { className?: string }) {
  return <RNText className={cn('text-lg font-semibold text-zinc-950 dark:text-zinc-50', className)} {...props} />;
}
export function CardDescription({ className, ...props }: TextProps & { className?: string }) {
  return <RNText className={cn('text-sm text-zinc-500 dark:text-zinc-400', className)} {...props} />;
}
export function CardContent({ className, ...props }: ViewProps & { className?: string }) {
  return <View className={cn('px-5 pb-5', className)} {...props} />;
}
export function CardFooter({ className, ...props }: ViewProps & { className?: string }) {
  return <View className={cn('flex-row items-center px-5 pb-5', className)} {...props} />;
}