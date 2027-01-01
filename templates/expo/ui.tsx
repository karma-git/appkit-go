import { createContext, useContext, useState } from "react";
import { View, Text, Pressable, TextInput } from "react-native";
export const light = {
  paper: "#f5f5f5",
  card: "#ffffff",
  ink: "#18181b",
  accent: "#41414a",
  line: "#aaaab4",
  good: "#09643c",
  bad: "#ae2323",
  tint: "#ededf0",
};
export const dark = {
  paper: "#161618",
  card: "#252527",
  ink: "#ffffff",
  accent: "#dddded",
  line: "#71717a",
  good: "#83f3bc",
  bad: "#ffb4ad",
  tint: "#35353a",
};
export const Theme = createContext(light);
// Card and Field adapted from React Native Reusables card and input (see NOTICE).
export function Card(props: React.ComponentProps<typeof View>) {
  const p = useContext(Theme);
  return (
    <View
      className="flex flex-col gap-4 rounded-2xl border p-5"
      style={{ backgroundColor: p.card, borderColor: p.line }}
      {...props}
    />
  );
}
export function Field(props: React.ComponentProps<typeof TextInput>) {
  const p = useContext(Theme),
    [focus, set] = useState(false);
  return (
    <TextInput
      className="flex min-h-12 w-full min-w-0 flex-row items-center rounded-md border px-3 py-1 text-base"
      style={{
        color: p.ink,
        borderColor: focus ? p.accent : p.line,
        borderWidth: focus ? 3 : 1,
        opacity: props.editable === false ? 0.5 : 1,
      }}
      onFocus={() => set(true)}
      onBlur={() => set(false)}
      {...props}
    />
  );
}
export function Button({
  label,
  run,
  disabled = false,
  selected,
  quiet = false,
}: {
  label: string;
  run: () => void;
  disabled?: boolean;
  selected?: boolean;
  quiet?: boolean;
}) {
  const p = useContext(Theme),
    [focus, set] = useState(false),
    option = selected !== undefined,
    plain = quiet || option;
  return (
    <Pressable
      {...(option
        ? {
            onKeyDown: (event: React.KeyboardEvent) => {
              if (!disabled && (event.key === " " || event.key === "Enter")) {
                event.preventDefault();
                run();
              }
            },
          }
        : {})}
      accessibilityRole={option ? "radio" : "button"}
      aria-checked={selected}
      accessibilityState={{ checked: selected, disabled }}
      disabled={disabled}
      onFocus={() => set(true)}
      onBlur={() => set(false)}
      onPress={run}
      className="min-h-12 justify-center rounded-xl px-4 py-3"
      style={({ pressed }) => ({
        borderWidth: 2,
        borderColor: selected ? p.accent : option ? p.line : "transparent",
        outlineWidth: focus ? 3 : 0,
        outlineOffset: 2,
        outlineColor: p.accent,
        outlineStyle: "solid",
        opacity: pressed ? 0.75 : disabled && !option ? 0.6 : 1,
        backgroundColor: selected ? p.tint : plain ? "transparent" : p.accent,
      })}
    >
      <Text
        style={{
          fontWeight: "600",
          fontSize: 17,
          textAlign: option ? "left" : "center",
          color: quiet ? p.accent : option ? p.ink : p.paper,
        }}
      >
        {option ? (selected ? "◉   " : "○   ") : ""}
        {label}
      </Text>
    </Pressable>
  );
}
export function Options({
  items,
  value,
  choose,
  locked = false,
  label,
}: {
  items: string[];
  value: number;
  choose: (i: number) => void;
  locked?: boolean;
  label: string;
}) {
  return (
    <View
      accessibilityRole="radiogroup"
      accessibilityLabel={label}
      className="gap-3"
    >
      {items.map((item, i) => (
        <Button
          key={i}
          selected={i === value}
          disabled={locked}
          label={String.fromCharCode(65 + i) + "    " + item}
          run={() => choose(i)}
        />
      ))}
    </View>
  );
}
export function Progress({ value, total }: { value: number; total: number }) {
  const p = useContext(Theme);
  return (
    <View
      accessibilityRole="progressbar"
      accessibilityValue={{ min: 0, max: total, now: value }}
      className="flex-row gap-1"
    >
      {Array.from({ length: total }, (_, i) => (
        <View
          key={i}
          className="h-2 flex-1 rounded-full"
          style={{ backgroundColor: i < value ? p.accent : p.line }}
        />
      ))}
    </View>
  );
}
export function Feedback({ message, ok }: { message: string; ok?: boolean }) {
  const p = useContext(Theme);
  return (
    <Text
      accessibilityRole="alert"
      accessibilityLiveRegion="polite"
      style={{
        fontSize: 16,
        color: ok === undefined ? p.ink : ok ? p.good : p.bad,
      }}
    >
      {message}
    </Text>
  );
}
