// Copyright (c) 2026 Probo Inc <hello@probo.com>.
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

import {
  documentClassifications,
  documentTypes,
  getDocumentClassificationLabel,
  getDocumentTypeLabel,
} from "@probo/helpers";
import { dateFormat } from "@probo/i18n";
import { Card } from "@probo/ui/src/v2/Card/Card";
import { CardSkeleton } from "@probo/ui/src/v2/Card/CardSkeleton";
import { ErrorBoundary } from "@probo/ui/src/v2/ErrorBoundary/ErrorBoundary";
import { DateField } from "@probo/ui/src/v2/form/DateField";
import { Select } from "@probo/ui/src/v2/Select/Select";
import { SelectItem } from "@probo/ui/src/v2/Select/SelectItem";
import { SelectPopup } from "@probo/ui/src/v2/Select/SelectPopup";
import { SelectTrigger } from "@probo/ui/src/v2/Select/SelectTrigger";
import { Heading } from "@probo/ui/src/v2/typography/Heading";
import { Text } from "@probo/ui/src/v2/typography/Text";
import { Suspense } from "react";
import { useTranslation } from "react-i18next";
import { graphql, type PreloadedQuery, useFragment, usePreloadedQuery } from "react-relay";

import type { DocumentHistoryContentQuery } from "#/__generated__/core/DocumentHistoryContentQuery.graphql";
import type { DocumentPropertiesSection_document$key } from "#/__generated__/core/DocumentPropertiesSection_document.graphql";
import type { DocumentPropertiesSection_version$key } from "#/__generated__/core/DocumentPropertiesSection_version.graphql";
import type { useUpdateDocumentMutation$variables } from "#/__generated__/core/useUpdateDocumentMutation.graphql";

import { useUpdateDocument } from "../_lib/useUpdateDocument";
import { useUpdateDocumentVersion } from "../_lib/useUpdateDocumentVersion";
import { documentProperties } from "../variants";

import { documentHistoryContentQuery } from "./DocumentHistory/DocumentHistoryContent";

const documentPropertiesSectionFragment = graphql`
  fragment DocumentPropertiesSection_document on Document {
    id
    documentType
    classification
    effectiveDate
    status
    writeMode
    canUpdate: permission(action: "core:document:update")
    pendingApprovalVersion {
      id
    }
    latestPublishedVersion {
      id
      effectiveDate
    }
  }
`;

const documentPropertiesSectionVersionFragment = graphql`
  fragment DocumentPropertiesSection_version on DocumentVersion {
    id
    document @required(action: THROW) {
      id
    }
    documentType
    classification
    effectiveDate
  }
`;

interface DocumentPropertiesSectionProps {
  documentKey: DocumentPropertiesSection_document$key;
  viewingRevision: boolean;
  revisionQueryRef: PreloadedQuery<DocumentHistoryContentQuery> | null;
}

export function DocumentPropertiesSection({
  documentKey,
  viewingRevision,
  revisionQueryRef,
}: DocumentPropertiesSectionProps) {
  if (!viewingRevision) {
    return <DocumentPropertiesSectionCard documentKey={documentKey} versionKey={null} />;
  }

  if (revisionQueryRef == null) {
    return <CardSkeleton size={4} />;
  }

  return (
    <ErrorBoundary fallback={null}>
      <Suspense fallback={<CardSkeleton size={4} />}>
        <DocumentPropertiesSectionLoaded documentKey={documentKey} queryRef={revisionQueryRef} />
      </Suspense>
    </ErrorBoundary>
  );
}

function DocumentPropertiesSectionLoaded({
  documentKey,
  queryRef,
}: {
  documentKey: DocumentPropertiesSection_document$key;
  queryRef: PreloadedQuery<DocumentHistoryContentQuery>;
}) {
  const data = usePreloadedQuery<DocumentHistoryContentQuery>(documentHistoryContentQuery, queryRef);
  const version = data.node.__typename === "Document" ? data.node.revision?.versions.at(-1) ?? null : null;

  return (
    <DocumentPropertiesSectionCard
      documentKey={documentKey}
      versionKey={version}
    />
  );
}

function DocumentPropertiesSectionCard({
  documentKey,
  versionKey,
}: {
  documentKey: DocumentPropertiesSection_document$key;
  versionKey: DocumentPropertiesSection_version$key | null;
}) {
  const document = useFragment(documentPropertiesSectionFragment, documentKey);
  const version = useFragment(documentPropertiesSectionVersionFragment, versionKey);
  const shownVersion = version != null && version.document.id === document.id ? version : null;
  const { t, i18n } = useTranslation("organizations/documents");
  const { t: tApp } = useTranslation();
  const [updateDocument, isUpdating] = useUpdateDocument();
  const [updateDocumentVersion, isUpdatingVersion] = useUpdateDocumentVersion();
  const { root, field, value } = documentProperties();
  const pending = document.pendingApprovalVersion != null;
  const locked = !document.canUpdate || document.status === "ARCHIVED" || pending || shownVersion != null;
  const canEditFields = !locked && document.writeMode !== "GENERATED";
  const canEditEffectiveDate = document.canUpdate
    && document.status !== "ARCHIVED"
    && !pending
    && document.writeMode !== "GENERATED";
  const documentType = shownVersion?.documentType ?? document.documentType;
  const classification = shownVersion?.classification ?? document.classification;
  const targetVersion = shownVersion ?? document.latestPublishedVersion;
  const effectiveDate = targetVersion != null ? targetVersion.effectiveDate : document.effectiveDate;

  function save(input: Omit<useUpdateDocumentMutation$variables["input"], "id">) {
    void updateDocument({
      variables: {
        input: {
          id: document.id,
          ...input,
        },
      },
    }).catch(() => {
      // Error toast is already shown by useMutation.
    });
  }

  function saveEffectiveDate(next: string) {
    const current = toInputDate(effectiveDate);
    if (next === current) {
      return;
    }

    const nextDate = next ? `${next}T00:00:00Z` : null;
    if (targetVersion != null) {
      void updateDocumentVersion({
        variables: {
          input: {
            documentVersionId: targetVersion.id,
            effectiveDate: nextDate,
          },
        },
      }).catch(() => {
        // Error toast is already shown by useMutation.
      });
      return;
    }

    save({ effectiveDate: nextDate });
  }

  return (
    <Card variant="soft" size={2}>
      <div className={root()}>
        <Heading level={2} size={2} weight="medium">
          {t("details.properties.title")}
        </Heading>
        <div className={field()}>
          <Text size={1} weight="medium">
            {t("details.properties.type")}
          </Text>
          {canEditFields
            ? (
                <Select
                  value={document.documentType}
                  disabled={isUpdating}
                  onValueChange={(next: string | null) => {
                    if (next == null || next === document.documentType) {
                      return;
                    }
                    save({ documentType: next as typeof document.documentType });
                  }}
                >
                  <SelectTrigger size={1} variant="ghost" aria-label={t("details.properties.type")}>
                    {(selected: string | null) => selected == null
                      ? null
                      : getDocumentTypeLabel(tApp, selected) ?? selected}
                  </SelectTrigger>
                  <SelectPopup>
                    {documentTypes.map(type => (
                      <SelectItem key={type} value={type}>
                        {getDocumentTypeLabel(tApp, type) ?? type}
                      </SelectItem>
                    ))}
                  </SelectPopup>
                </Select>
              )
            : (
                <Text size={1} highContrast className={value()}>
                  {getDocumentTypeLabel(tApp, documentType) ?? documentType}
                </Text>
              )}
        </div>
        <div className={field()}>
          <Text size={1} weight="medium">
            {t("details.properties.classification")}
          </Text>
          {canEditFields
            ? (
                <Select
                  value={document.classification}
                  disabled={isUpdating}
                  onValueChange={(next: string | null) => {
                    if (next == null || next === document.classification) {
                      return;
                    }
                    save({ classification: next as typeof document.classification });
                  }}
                >
                  <SelectTrigger size={1} variant="ghost" aria-label={t("details.properties.classification")}>
                    {(selected: string | null) => selected == null
                      ? null
                      : getDocumentClassificationLabel(tApp, selected) ?? selected}
                  </SelectTrigger>
                  <SelectPopup>
                    {documentClassifications.map(classification => (
                      <SelectItem key={classification} value={classification}>
                        {getDocumentClassificationLabel(tApp, classification) ?? classification}
                      </SelectItem>
                    ))}
                  </SelectPopup>
                </Select>
              )
            : (
                <Text size={1} highContrast className={value()}>
                  {getDocumentClassificationLabel(tApp, classification) ?? classification}
                </Text>
              )}
        </div>
        {(canEditEffectiveDate || effectiveDate != null) && (
          <div className={field()}>
            <Text size={1} weight="medium">
              {t("details.properties.effectiveDate")}
            </Text>
            {canEditEffectiveDate
              ? (
                  <DateField
                    size={1}
                    aria-label={t("details.properties.effectiveDate")}
                    value={toInputDate(effectiveDate)}
                    locale={i18n.language}
                    disabled={isUpdating || isUpdatingVersion}
                    nullable
                    onValueChange={saveEffectiveDate}
                  />
                )
              : (
                  <Text size={1} highContrast className={value()}>
                    {dateFormat(i18n.language, toInputDate(effectiveDate))}
                  </Text>
                )}
          </div>
        )}
      </div>
    </Card>
  );
}

function toInputDate(value: string | null | undefined) {
  if (value == null || value === "") {
    return "";
  }
  return value.split("T")[0] ?? "";
}
