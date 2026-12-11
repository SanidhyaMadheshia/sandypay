import * as React from 'react';
import { Text as RNText, type TextProps } from 'react-native';

import { cn } from '@/lib/utils';

export const TextClassContext = React.createContext<string | undefined>(undefined);

export function Text({ className, ...props }: TextProps & { className?: string }) {
  const textClass = React.useContext(TextClassContext);
  return <RNText className={cn('text-sm text-zinc-950 dark:text-zinc-50', textClass, className)} {...props} />;
}