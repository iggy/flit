import 'dart:typed_data';

import 'package:connectrpc/connect.dart' as connect;
import 'package:flit/core/errors/gateway_error.dart';
import 'package:flit/data/flit/flit_repository_impl.dart';
import 'package:flit/data/flit/flit_transport.dart';
import 'package:flit_api/flit_api.dart' as pb;
import 'package:flutter_test/flutter_test.dart';
import 'package:protobuf/well_known_types/google/protobuf/timestamp.pb.dart'
    as pbts;

void main() {
  test('healthWarnings calls Health with the device token', () async {
    connect.HttpRequest? seen;
    final since = DateTime.utc(2026, 12, 19, 8);
    final body = pb.HealthResponse(
      status: pb.HealthResponse_Status.STATUS_SERVING,
      warnings: <pb.HealthWarning>[
        pb.HealthWarning(
          id: 'safety_check_self_test',
          message: 'The shell safety check failed its self-test.',
          since: pbts.Timestamp.fromDateTime(since),
        ),
      ],
    ).writeToBuffer();
    final repo = FlitRepositoryImpl(
      createFlitTransport(
        baseUrl: 'http://flit.test',
        token: 'flitd_secret',
        httpClient: (req) async {
          seen = req;
          return connect.HttpResponse(
            200,
            connect.Headers()..['content-type'] = 'application/proto',
            Stream<Uint8List>.value(body),
            connect.Headers(),
          );
        },
      ),
    );

    final warnings = await repo.healthWarnings();
    expect(warnings, hasLength(1));
    expect(warnings.single.id, 'safety_check_self_test');
    expect(warnings.single.since, since);
    expect(seen?.url, endsWith('/flit.v1.SystemService/Health'));
    expect(seen?.header['authorization'], 'Bearer flitd_secret');
  });

  test('a server with nothing to report gives an empty list', () async {
    final body = pb.HealthResponse(
      status: pb.HealthResponse_Status.STATUS_SERVING,
    ).writeToBuffer();
    final repo = FlitRepositoryImpl(
      createFlitTransport(
        baseUrl: 'http://flit.test',
        token: 't',
        httpClient: (req) async => connect.HttpResponse(
          200,
          connect.Headers()..['content-type'] = 'application/proto',
          Stream<Uint8List>.value(body),
          connect.Headers(),
        ),
      ),
    );
    expect(await repo.healthWarnings(), isEmpty);
  });

  test('a failed call is a GatewayException', () async {
    final repo = FlitRepositoryImpl(
      createFlitTransport(
        baseUrl: 'http://flit.test',
        token: 't',
        httpClient: (req) async => throw StateError('no route'),
      ),
    );
    await expectLater(repo.healthWarnings(), throwsA(isA<GatewayException>()));
  });
}
