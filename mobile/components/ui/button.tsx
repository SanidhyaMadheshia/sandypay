import * as React from 'react';
import { Pressable, Text as RNText } from 'react-native';
import { cva, type VariantProps } from 'class-variance-authority';

import { cn } from '@/lib/utils';

const buttonVariants = cva('flex-row items-center justify-center rounded-md active:opacity-80', {
  variants: {
    variant: {
      default: 'bg-zinc-900 dark:bg-zinc-50',
      secondary: 'bg-zinc-100 dark:bg-zinc-800',
      outline: 'border border-zinc-200 bg-transparent dark:border-zinc-700',
      ghost: 'bg-transparent',
      destructive: 'bg-red-600',
    },
    size: {
      default: 'h-11 px-4',
      sm: 'h-9 px-3',
      lg: 'h-12 px-6',
    },
  },
  defaultVariants: { variant: 'default', size: 'default' },
});

const buttonTextVariants = cva('text-sm font-medium', {
  variants: {
    variant: {
      default: 'text-white dark:text-zinc-900',
      secondary: 'text-zinc-900 dark:text-zinc-50',
      outline: 'text-zinc-900 dark:text-zinc-50',
      ghost: 'text-zinc-900 dark:text-zinc-50',
      destructive: 'text-white',
    },
  },
  defaultVariants: { variant: 'default' },
});

type ButtonProps = React.ComponentProps<typeof Pressable> &
  VariantProps<typeof buttonVariants> & { className?: string };

export function Button({ className, variant, size, children, ...props }: ButtonProps) {
  return (
    <Pressable className={cn(buttonVariants({ variant, size }), className)} {...props}>
      {typeof children === 'string' || typeof children === 'number' ? (
        <RNText className={buttonTextVariants({ variant })}>{children}</RNText>
      ) : (
        children
      )}
    </Pressable>
  );
}